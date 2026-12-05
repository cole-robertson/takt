package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"takt.now/takt/internal/selfupdate"
)

// shadowChecks warns when a takt comes before the package's on PATH: the
// package manager updates /usr/bin/takt, never the other one, which then
// runs an old build (a per-user install's ~/.local/bin/takt, or a copy an
// install from before the package left in /usr/local/bin).
func shadowChecks() []check {
	if runtime.GOOS != "linux" {
		return nil
	}
	home, _ := os.UserHomeDir()
	return shadowCheck(selfupdate.PackagedPath, home, exec.LookPath)
}

func shadowCheck(pkg, home string, lookPath func(string) (string, error)) []check {
	if st, err := os.Stat(pkg); err != nil || st.IsDir() {
		return nil // no package here
	}
	found, err := lookPath("takt")
	if err != nil {
		return nil
	}
	if abs, err := filepath.Abs(found); err == nil {
		found = abs
	}
	same := found == pkg
	if r, err := filepath.EvalSymlinks(found); err == nil {
		same = same || r == pkg
	}
	if same {
		return nil
	}
	fix := "sudo rm " + found
	if home != "" && strings.HasPrefix(found, home+string(filepath.Separator)) {
		fix = "rm " + found
	}
	return []check{{Section: "machine", Name: "PATH", Status: checkWarning,
		Message: fmt.Sprintf("%s comes before the package's %s on PATH, and the package manager never updates it.", found, pkg), Fix: fix}}
}
