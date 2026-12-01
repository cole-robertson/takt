package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
)

// A coordinator refuses to start on a machine whose worker belongs to
// another machine's fleet, and says why; one with a state directory of its
// own (a test, a staged one) may.
func TestSecondCoordinatorRefused(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	_ = os.MkdirAll(state, 0o700)
	marker := filepath.Join(dir, "system.json")
	m, _ := json.Marshal(paths.System{Account: "takt", Home: dir, State: state, Cache: dir, Bin: dir})
	_ = os.WriteFile(marker, m, 0o644)
	t.Setenv("TAKT_SYSTEM_MARKER", marker)
	paths.ReloadSystem()
	t.Cleanup(paths.ReloadSystem)

	if why := secondCoordinator(""); why != "" {
		t.Fatalf("not joined, yet refused: %s", why)
	}
	b, _ := json.Marshal(map[string]string{"url": "https://192.0.2.10:7743", "pin": "sha256//other", "token": "t", "name": "flow"})
	_ = os.WriteFile(filepath.Join(state, "worker.json"), b, 0o640)
	why := secondCoordinator("")
	if !strings.Contains(why, "belongs to the fleet of https://192.0.2.10:7743") || !strings.Contains(why, "takt remove flow") {
		t.Fatalf("refusal: %q", why)
	}
	if why := secondCoordinator(t.TempDir()); why != "" {
		t.Fatalf("a coordinator with its own state dir refused: %s", why)
	}
}
