package coord

import (
	"os"
	"path/filepath"
	"testing"

	"takt.now/takt/internal/paths"
)

// A session with a HOME of its own (a bot's sandbox) on a machine with no
// system install finds no fleet; the agent hook then lets its commands run
// as typed instead of moving them into a takt run that would be refused.
func TestASessionWithItsOwnHomeSeesNoFleet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("TAKT_SYSTEM_MARKER", filepath.Join(home, "no-system-install.json"))
	t.Setenv("TAKT_STATE_DIR", "")
	paths.ReloadSystem()
	t.Cleanup(paths.ReloadSystem)

	if !SeesNoFleet("") {
		t.Fatal("a session with an empty HOME and no system install sees a fleet")
	}
	// An explicit state directory means a coordinator's socket: a fleet.
	state := filepath.Join(home, "state")
	_ = os.MkdirAll(state, 0o755)
	if SeesNoFleet(state) {
		t.Fatal("a session given TAKT_STATE_DIR sees no fleet")
	}
}
