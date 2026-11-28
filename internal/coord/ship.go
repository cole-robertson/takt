package coord

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/model"
)

// SubmitRequest wraps model.Job with in-memory sealed secrets (never persisted).
type SubmitRequest struct {
	model.Job
	SealedSecrets map[string]string `json:"sealed_secrets,omitempty"`
}

// shipBundleOverSSH streams a git bundle for j.SnapshotRef from the coordinator's
// bare repo directly into the remote worker's OS cache mirror over the existing SSH pool.
func (c *Coordinator) shipBundleOverSSH(ctx context.Context, m model.Machine, j model.Job) error {
	bareRepo := filepath.Join(c.stateDir, "repos", j.RepoID+".git")
	bundleCmd := exec.CommandContext(ctx, "git", "-C", bareRepo, "bundle", "create", "-", j.SnapshotRef)
	var bundleBuf, errBuf bytes.Buffer
	bundleCmd.Stdout = &bundleBuf
	bundleCmd.Stderr = &errBuf
	if err := bundleCmd.Run(); err != nil {
		return fmt.Errorf("create bundle: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}

	var remoteCmd string
	if m.OS == "darwin" {
		remoteCmd = fmt.Sprintf(
			`sh -c 'dir="$HOME/Library/Caches/takt/mirrors/%s.git"; mkdir -p "$dir"; [ -f "$dir/HEAD" ] || git -C "$dir" init --bare -q; tmp=$(mktemp); cat > "$tmp"; git -C "$dir" fetch --force -q "$tmp" "%s:%s"; rc=$?; rm -f "$tmp"; exit $rc'`,
			j.RepoID, j.SnapshotRef, j.SnapshotRef,
		)
	} else {
		remoteCmd = fmt.Sprintf(
			`sh -c 'dir="${XDG_CACHE_HOME:-$HOME/.cache}/takt/mirrors/%s.git"; mkdir -p "$dir"; [ -f "$dir/HEAD" ] || git -C "$dir" init --bare -q; tmp=$(mktemp); cat > "$tmp"; git -C "$dir" fetch --force -q "$tmp" "%s:%s"; rc=$?; rm -f "$tmp"; exit $rc'`,
			j.RepoID, j.SnapshotRef, j.SnapshotRef,
		)
	}
	var stderr bytes.Buffer
	if err := c.sshPool.Run(ctx, m.SSHHost, remoteCmd, bytes.NewReader(bundleBuf.Bytes()), nil, &stderr); err != nil {
		return fmt.Errorf("unbundle on %s: %w (%s)", m.Name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// collectArtifacts copies declared artifact paths/globs from the worker's job checkout
// into the coordinator's content-addressed blob cache and the submitter's WorkDir.
func (c *Coordinator) collectArtifacts(ctx context.Context, m model.Machine, j model.Job) ([]string, error) {
	if len(j.Artifacts) == 0 || j.WorkDir == "" {
		return nil, nil
	}
	blobDir := filepath.Join(c.stateDir, "blobs")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, err
	}

	if m.SSHHost == "local" {
		srcRoot := j.WorkDir
		if j.SnapshotRef != "" && j.RepoID != "" {
			if base, err := os.UserCacheDir(); err == nil && base != "" {
				cand := filepath.Join(base, "takt", "worktrees", j.RepoID, j.ID)
				if st, err := os.Stat(cand); err == nil && st.IsDir() {
					srcRoot = cand
				}
			}
		}
		var collected []string
		for _, pat := range j.Artifacts {
			matches, err := filepath.Glob(filepath.Join(srcRoot, pat))
			if err != nil {
				continue
			}
			for _, src := range matches {
				st, err := os.Stat(src)
				if err != nil || st.IsDir() {
					continue
				}
				rel, err := filepath.Rel(srcRoot, src)
				if err != nil || strings.HasPrefix(rel, "..") {
					continue
				}
				data, err := os.ReadFile(src)
				if err != nil {
					return collected, err
				}
				if err := storeBlobAndWrite(blobDir, j.WorkDir, rel, data); err != nil {
					return collected, err
				}
				collected = append(collected, rel)
			}
		}
		return collected, nil
	}

	// Remote SSH worker: stream matching files back as a gzipped tar over the coordinator's SSH pool.
	var quotedPats []string
	for _, p := range j.Artifacts {
		quotedPats = append(quotedPats, "'"+strings.ReplaceAll(p, "'", `'\''`)+"'")
	}
	var srcDirExpr string
	if j.SnapshotRef != "" && j.RepoID != "" {
		if m.OS == "darwin" {
			srcDirExpr = fmt.Sprintf(`"$HOME/Library/Caches/takt/worktrees/%s/%s"`, j.RepoID, j.ID)
		} else {
			srcDirExpr = fmt.Sprintf(`"${XDG_CACHE_HOME:-$HOME/.cache}/takt/worktrees/%s/%s"`, j.RepoID, j.ID)
		}
	} else {
		srcDirExpr = fmt.Sprintf(`%q`, j.WorkDir)
	}
	// Pass script to /bin/sh on stdin so remote login shells like fish never glob or misquote it.
	remoteScript := fmt.Sprintf(
		"cd %s || exit 1\nfiles=\"\"\nfor p in %s; do\n  for f in $p; do\n    [ -f \"$f\" ] && files=\"$files $f\"\n  done\ndone\nif [ -n \"$files\" ]; then\n  COPYFILE_DISABLE=1 tar -czf - $files\nfi\n",
		srcDirExpr, strings.Join(quotedPats, " "),
	)
	var tarBuf, stderr bytes.Buffer
	if err := c.sshPool.Run(ctx, m.SSHHost, "/bin/sh", strings.NewReader(remoteScript), &tarBuf, &stderr); err != nil {
		return nil, fmt.Errorf("collect artifacts from %s: %w (%s)", m.Name, err, strings.TrimSpace(stderr.String()))
	}
	if tarBuf.Len() == 0 {
		return nil, nil
	}
	gz, err := gzip.NewReader(&tarBuf)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var collected []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return collected, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		cleanRel := filepath.Clean(hdr.Name)
		if filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return collected, err
		}
		if err := storeBlobAndWrite(blobDir, j.WorkDir, cleanRel, data); err != nil {
			return collected, err
		}
		collected = append(collected, cleanRel)
	}
	return collected, nil
}

func storeBlobAndWrite(blobDir, destRoot, rel string, data []byte) error {
	sum := sha256.Sum256(data)
	blobPath := filepath.Join(blobDir, hex.EncodeToString(sum[:]))
	if _, err := os.Stat(blobPath); os.IsNotExist(err) {
		if err := os.WriteFile(blobPath, data, 0o644); err != nil {
			return err
		}
	}
	dst := filepath.Join(destRoot, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
