package main

import (
	"os"
	"path/filepath"
	"testing"
)

// takt uninstall on a Windows system install left the installer's own copy
// of takt in %LOCALAPPDATA%\takt\bin: it goes too now, and when the takt
// that runs uninstall is that copy, it knows, to move itself out first.
// The rest of %LOCALAPPDATA%\takt isn't the installer's, so it isn't named.
func TestInstallerCopyIsFound(t *testing.T) {
	local := t.TempDir()
	if bin, _ := installerCopy(filepath.Join(t.TempDir(), "takt.exe"), local); bin != "" {
		t.Errorf("no copy, found %q", bin)
	}
	if err := os.MkdirAll(filepath.Join(local, "takt", "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if bin, _ := installerCopy(filepath.Join(t.TempDir(), "takt.exe"), local); bin != "" {
		t.Errorf("a state folder, no copy, found %q", bin)
	}
	copyBin := filepath.Join(local, "takt", "bin")
	if err := os.MkdirAll(copyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, running := installerCopy(filepath.Join(t.TempDir(), "takt.exe"), local)
	if bin != copyBin || running {
		t.Errorf("another takt: %q, running %v", bin, running)
	}
	bin, running = installerCopy(filepath.Join(copyBin, "takt.exe"), local)
	if bin != copyBin || !running {
		t.Errorf("the copy itself: %q, running %v", bin, running)
	}
	if bin, _ := installerCopy(filepath.Join(copyBin, "takt.exe"), ""); bin != "" {
		t.Errorf("no LOCALAPPDATA: %q", bin)
	}
}
