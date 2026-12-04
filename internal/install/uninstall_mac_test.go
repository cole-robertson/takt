package install

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// takt uninstall on a Mac left now.takt.linuxvm loaded (launchctl list
// still showed it): it boots out and removes the Linux VM's agent with
// the coordinator's and the worker's.
func TestUninstallMacAgentsIncludeLinuxVM(t *testing.T) {
	if !slices.Contains(macLaunchAgents, "now.takt.linuxvm") {
		t.Errorf("%v", macLaunchAgents)
	}
}

// The ~/.tart note says how big it is: tens of GB matter.
func TestTartNoteSaysSize(t *testing.T) {
	for kb, want := range map[int64]string{
		31 << 20:  "Tart's VM images in ~/.tart stay (31.0 GB): rm -rf ~/.tart removes them",
		512 << 10: "Tart's VM images in ~/.tart stay (512 MB): rm -rf ~/.tart removes them",
		-1:        "Tart's VM images in ~/.tart stay: rm -rf ~/.tart removes them",
	} {
		if got := tartNote(kb); got != want {
			t.Errorf("%d KB: %q", kb, got)
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "disk.img"), make([]byte, 64<<10), 0o644)
	if kb := diskUsageKB(dir); kb < 64 {
		t.Errorf("du: %d KB", kb)
	}
}
