package coord

import (
	"bytes"
	"context"
	"fmt"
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
	bundleCmd := exec.CommandContext(ctx, "git", append([]string{"-c", "safe.directory=*", "-C", bareRepo, "bundle", "create", "-"}, refs...)...) // its own store, whoever owns its files (a moved state)
	var bundleBuf, errBuf bytes.Buffer
	bundleCmd.Stdout = &bundleBuf
	bundleCmd.Stderr = &errBuf
	if err := bundleCmd.Run(); err != nil {
		return fmt.Errorf("create bundle: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}

	if err := c.remoteFor(m).ReceiveBundle(ctx, j.RepoID, &bundleBuf); err != nil {
		return fmt.Errorf("unbundle on %s: %w", m.Name, err)
	}
	// Each repository it builds against (--with) goes to its own mirror there.
	for _, w := range j.With {
		bundleCmd := exec.CommandContext(ctx, "git", "-c", "safe.directory=*", "-C", filepath.Join(c.stateDir, "repos", w.RepoID+".git"), "bundle", "create", "-", w.SnapshotRef)
		var buf, errBuf bytes.Buffer
		bundleCmd.Stdout = &buf
		bundleCmd.Stderr = &errBuf
		if err := bundleCmd.Run(); err != nil {
			return fmt.Errorf("create bundle of --with %s: %w (%s)", w.Path, err, strings.TrimSpace(errBuf.String()))
		}
		if err := c.remoteFor(m).ReceiveBundle(ctx, w.RepoID, &buf); err != nil {
			return fmt.Errorf("unbundle --with %s on %s: %w", w.Path, m.Name, err)
		}
	}
	return nil
}

// collectArtifacts gets j's declared artifact paths/globs from the worker's
// job checkout and writes them into the submitter's WorkDir, or keeps them
// for the submitter's client to write (keepsArtifacts; kept is true then).
// data is the tarball, for the jobs attached to j (shareArtifacts).
func (c *Coordinator) collectArtifacts(ctx context.Context, m model.Machine, j model.Job) (files []string, kept bool, data []byte, err error) {
	if len(j.Artifacts) == 0 || j.WorkDir == "" {
		return nil, false, nil, nil
	}
	if j.Here {
		return nil, false, nil, nil // it ran in WorkDir, so its files are already in place
	}
	// The worker sends matching files back as a gzipped tar.
	repoID, jobID := "", ""
	if j.SnapshotRef != "" && j.RepoID != "" {
		repoID, jobID = j.RepoID, j.ID
	}
	data, err = c.remoteFor(m).CollectArtifacts(ctx, repoID, jobID, j.WorkDir, workerArtifactPatterns(j))
	if err != nil {
		return nil, false, nil, fmt.Errorf("collect artifacts from %s: %w", m.Name, err)
	}
	if data, err = artifactsFromSubmitDir(j, data); err != nil {
		return nil, false, nil, fmt.Errorf("artifacts from %s: %w", m.Name, err)
	}
	if len(data) == 0 {
		return nil, false, nil, nil
	}
	if c.keepsArtifacts(j) {
		files, err := c.keepArtifacts(j.ID, data)
		return files, true, data, err
	}
	files, err = writeArtifacts(j.WorkDir, data)
	return files, false, data, err
}

// writeArtifact puts an artifact the job made at rel under destRoot.
func writeArtifact(destRoot, rel string, data []byte) error {
	dst := filepath.Join(destRoot, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
