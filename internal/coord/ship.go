package coord

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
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

// shipBundle sends the worker a git bundle of j's snapshot (and the default
// branch beside it) from the coordinator's bare repo, into its mirror.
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

	if err := c.remoteFor(m).ReceiveBundle(ctx, j.RepoID, &bundleBuf); err != nil {
		return fmt.Errorf("unbundle on %s: %w", m.Name, err)
	}
	return nil
}

// collectArtifacts copies declared artifact paths/globs from the worker's job checkout
// into the submitter's WorkDir.
func (c *Coordinator) collectArtifacts(ctx context.Context, m model.Machine, j model.Job) ([]string, error) {
	if len(j.Artifacts) == 0 || j.WorkDir == "" {
		return nil, nil
	}
	if j.Here {
		return nil, nil // it ran in WorkDir, so its files are already in place
	}
	if j.Submitter != "" {
		// WorkDir is a path on the submitting machine, not on this one.
		return nil, fmt.Errorf("artifacts aren't copied back to %s yet: it submitted over the network", j.Submitter)
	}
	// The worker sends matching files back as a gzipped tar.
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
		if err := writeArtifact(j.WorkDir, cleanRel, data); err != nil {
			return collected, err
		}
		collected = append(collected, cleanRel)
	}
	return collected, nil
}

// writeArtifact puts an artifact the job made at rel under destRoot.
func writeArtifact(destRoot, rel string, data []byte) error {
	dst := filepath.Join(destRoot, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
