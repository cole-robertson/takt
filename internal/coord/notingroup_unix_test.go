//go:build !windows

package coord

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/worker"
)

// Right after a join, a session from before it isn't in Takt's group, so
// it can't read the worker's config: every call says only that, and what
// to do, not that the machine is in no fleet.
func TestASessionOutsideTaktsGroupIsToldToLogInAgain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	_ = os.MkdirAll(state, 0o755)
	marker := filepath.Join(dir, "system.json")
	m, _ := json.Marshal(paths.System{Account: "takt", Home: dir, State: state, Cache: filepath.Join(dir, "cache"), Bin: dir})
	_ = os.WriteFile(marker, m, 0o644)
	_ = os.WriteFile(filepath.Join(state, "worker.json"), []byte(`{"url":"https://coord.example:7743","token":"tkj_x","pin":"sha256//x","name":"newbox"}`), 0o000)
	t.Setenv("TAKT_SYSTEM_MARKER", marker)
	t.Setenv("TAKT_STATE_DIR", "")
	paths.ReloadSystem()
	t.Cleanup(paths.ReloadSystem)

	_, err := NewClient("").Status(context.Background())
	if !errors.Is(err, worker.ErrNotInGroup) || !errors.Is(err, ErrNotJoined) {
		t.Fatalf("got %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "log out and back in, or run newgrp takt") || strings.Contains(msg, "isn't part of a Takt fleet") {
		t.Fatalf("message: %s", msg)
	}
}
