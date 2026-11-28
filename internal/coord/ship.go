package coord

import (
	"bytes"
	"context"
	"fmt"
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
