package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A takt earlier on PATH than the package's, which the package manager
// never updates, gets a warning with the command that removes it.
func TestDoctorWarnsAboutATaktBeforeThePackages(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "usr", "bin", "takt")
	os.MkdirAll(filepath.Dir(pkg), 0o755)
	os.WriteFile(pkg, []byte("x"), 0o755)
	home := filepath.Join(dir, "home")
	own := filepath.Join(home, ".local", "bin", "takt")
	look := func(found string) func(string) (string, error) {
		return func(string) (string, error) { return found, nil }
	}

	got := shadowCheck(pkg, home, look(own))
	if len(got) != 1 || got[0].Status != checkWarning || got[0].Fix != "rm "+own || !strings.Contains(got[0].Message, "never updates it") {
		t.Fatalf("checks = %+v", got)
	}
	if got := shadowCheck(pkg, home, look("/usr/local/bin/takt")); len(got) != 1 || got[0].Fix != "sudo rm /usr/local/bin/takt" {
		t.Errorf("a copy outside home: %+v", got)
	}
	if got := shadowCheck(pkg, home, look(pkg)); got != nil {
		t.Errorf("the package's own: %+v", got)
	}
	link := filepath.Join(dir, "link")
	os.Symlink(pkg, link)
	if got := shadowCheck(pkg, home, look(link)); got != nil {
		t.Errorf("a link to the package's: %+v", got)
	}
	if got := shadowCheck(filepath.Join(dir, "none"), home, look(own)); got != nil {
		t.Errorf("no package: %+v", got)
	}
	if got := shadowCheck(pkg, home, func(string) (string, error) { return "", errors.New("not found") }); got != nil {
		t.Errorf("no takt on PATH: %+v", got)
	}
}
