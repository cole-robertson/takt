//go:build !windows

package worker

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A --here job as another person goes through sudo, and its inner shell
// enters the checkout itself (the worker may not) and runs the command.
func TestShellArgvAsPerson(t *testing.T) {
	if got := shellArgv("make", "", "/w"); !slices.Equal(got, []string{"sh", "-c", "make"}) {
		t.Fatalf("as the worker: %q", got)
	}
	got := shellArgv("make", "ann", "/home/ann/w")
	if !slices.Equal(got[:7], []string{"sudo", "-n", "-E", "-H", "-u", "ann", "--"}) || got[len(got)-2] != "make" || got[len(got)-1] != "/home/ann/w" {
		t.Fatalf("as ann: %q", got)
	}
	dir := t.TempDir()
	out, err := exec.Command("sh", append([]string{"-c", hereShell}, "sh", "pwd; echo \"$PATH\"", dir)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if r, _ := filepath.EvalSymlinks(dir); lines[0] != dir && lines[0] != r {
		t.Fatalf("ran in %q, want %q", lines[0], dir)
	}
	if !strings.Contains(lines[1], "/.local/bin:") {
		t.Fatalf("PATH %q", lines[1])
	}
	if err := exec.Command("sh", "-c", hereShell, "sh", "true", filepath.Join(dir, "missing")).Run(); err == nil {
		t.Fatal("a missing folder ran anyway")
	}
}
