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

// shipBundle streams a git bundle for j.SnapshotRef from the coordinator's
// bare repo directly into the remote worker's OS cache mirror over the existing SSH pool.
func (c *Coordinator) shipBundle(ctx context.Context, m model.Machine, j model.Job) error {
	bareRepo := filepath.Join(c.stateDir, "repos", j.RepoID+".git")
	refs := []string{j.SnapshotRef}
	if j.BaseRef != "" {
		refs = append(refs, j.BaseRef)
	}
	bundleCmd := exec.CommandContext(ctx, "git", append([]string{"-C", bareRepo, "bundle", "create", "-"}, refs...)...)
	var bundleBuf, errBuf bytes.Buffer
	bundleCmd.Stdout = &bundleBuf
	bundleCmd.Stderr = &errBuf
	if err := bundleCmd.Run(); err != nil {
		return fmt.Errorf("create bundle: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}

	if err := c.remoteFor(m).ReceiveBundle(ctx, j.RepoID, j.SnapshotRef, bytes.NewReader(bundleBuf.Bytes())); err != nil {
		return fmt.Errorf("unbundle on %s: %w", m.Name, err)
	}
	// The default branch from the same bundle, in a call of its own so a
	// worker on an older build still takes it; without it the job runs anyway.
	if j.BaseRef != "" {
		if err := c.remoteFor(m).ReceiveBundle(ctx, j.RepoID, j.BaseRef, bytes.NewReader(bundleBuf.Bytes())); err != nil {
			fmt.Fprintf(os.Stderr, "takt: %s: no origin/%s for job %s: %v\n", m.Name, j.BaseBranch, j.ID, err)
		}
	}
	return nil
}

// collectArtifacts copies declared artifact paths/globs from the worker's job checkout
// into the coordinator's content-addressed blob cache and the submitter's WorkDir.
func (c *Coordinator) collectArtifacts(ctx context.Context, m model.Machine, j model.Job) ([]string, error) {
	if len(j.Artifacts) == 0 || j.WorkDir == "" {
		return nil, nil
	}
	if j.Submitter != "" {
		// WorkDir is a path on the submitting machine, not on this one.
		if j.Here {
			return nil, nil // it ran there, so its files are already in place
		}
		return nil, fmt.Errorf("artifacts aren't copied back to %s yet: it submitted over the network", j.Submitter)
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

	// A remote worker sends matching files back as a gzipped tar.
	repoID, jobID := "", ""
	if j.SnapshotRef != "" && j.RepoID != "" {
		repoID, jobID = j.RepoID, j.ID
	}
	data, err := c.remoteFor(m).CollectArtifacts(ctx, repoID, jobID, j.WorkDir, j.Artifacts)
	if err != nil {
		return nil, fmt.Errorf("collect artifacts from %s: %w", m.Name, err)
	}
	tarBuf := bytes.NewBuffer(data)
	if tarBuf.Len() == 0 {
		return nil, nil
	}
	gz, err := gzip.NewReader(tarBuf)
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
