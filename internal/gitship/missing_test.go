package gitship

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fresh Fedora or Arch image, or a stock Windows PC, has no git, and a
// Mac without the Command Line Tools has only a stub: "git init there"
// can't help, so Takt says what to install instead.
func TestGitMissing(t *testing.T) {
	oldLook, oldDev, oldDirs := lookPath, macDeveloperDir, windowsGitDirs
	t.Cleanup(func() { lookPath, macDeveloperDir, windowsGitDirs = oldLook, oldDev, oldDirs })
	windowsGitDirs = func() []string { return nil }
	none := func(string) (string, error) { return "", errors.New("not found") }
	some := func(string) (string, error) { return "/usr/bin/git", nil }

	lookPath = none
	if missing, install := gitMissing("linux", ""); !missing || !strings.Contains(install, "sudo dnf install git") || !strings.Contains(install, "sudo apt install git") {
		t.Errorf("linux without git: %v %q", missing, install)
	}
	if missing, install := gitMissing("windows", ""); !missing || !strings.Contains(install, "Git for Windows") {
		t.Errorf("windows without git: %v %q", missing, install)
	}
	lookPath = some
	if missing, _ := gitMissing("linux", ""); missing {
		t.Error("linux with git")
	}

	// A Mac: the stub is on the PATH either way; the developer folder
	// decides.
	macDeveloperDir = func() (string, error) { return "", errors.New("unable to get active developer directory") }
	if missing, install := gitMissing("darwin", ""); !missing || !strings.Contains(install, "xcode-select --install") {
		t.Errorf("mac without the tools: %v %q", missing, install)
	}
	dev := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dev, "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "usr", "bin", "git"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	macDeveloperDir = func() (string, error) { return dev, nil }
	if missing, _ := gitMissing("darwin", ""); missing {
		t.Error("mac with the tools")
	}
}
