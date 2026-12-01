package sysinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/paths"
)

// A machine whose worker dials another machine's coordinator is a worker
// of that fleet: its move installs no coordinator. One whose worker dials
// itself (by loopback, or by the key of the coordinator it keeps) is the
// coordinator's own machine.
func TestWorkerOf(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	_ = os.MkdirAll(state, 0o700)
	marker := filepath.Join(dir, "system.json")
	m, _ := json.Marshal(paths.System{Account: "takt", Home: dir, State: state, Cache: dir, Bin: dir})
	_ = os.WriteFile(marker, m, 0o644)
	t.Setenv("TAKT_SYSTEM_MARKER", marker)
	paths.ReloadSystem()
	t.Cleanup(paths.ReloadSystem)
	write := func(url, pin string) {
		b, _ := json.Marshal(map[string]string{"url": url, "pin": pin, "token": "t", "name": "flow"})
		if err := os.WriteFile(filepath.Join(state, "worker.json"), b, 0o640); err != nil {
			t.Fatal(err)
		}
	}

	if got := WorkerOf(""); got != "" {
		t.Fatalf("not joined: %q", got)
	}
	write("https://192.0.2.10:7743", "sha256//someone-else")
	if got := WorkerOf(""); got != "https://192.0.2.10:7743" {
		t.Fatalf("a worker of another fleet: %q", got)
	}
	write("https://127.0.0.1:7743", "sha256//x")
	if got := WorkerOf(""); got != "" {
		t.Fatalf("its own coordinator by loopback: %q", got)
	}
	// Its own coordinator by a name this machine doesn't know as its own:
	// the key it pinned is the one the coordinator here keeps.
	_, pin, err := link.LoadOrCreateCert(state)
	if err != nil {
		t.Fatal(err)
	}
	write("https://coordinator-alias.example:7743", pin)
	if got := WorkerOf(""); got != "" {
		t.Fatalf("its own coordinator by its key: %q", got)
	}
	if own, ok := link.OwnPin(state); !ok || own != pin {
		t.Fatalf("OwnPin %q, want %q", own, pin)
	}
}
