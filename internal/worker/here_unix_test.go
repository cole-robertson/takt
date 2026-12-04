//go:build !windows

package worker

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A --here job as another person goes through sudo to here-shell, whose
// words carry no "$" for systemd-run to touch; here-shell's environment
// puts the person's tools first.
func TestShellArgvAsPerson(t *testing.T) {
	if got := shellArgv("make", "", "/w", nil); !slices.Equal(got, []string{"sh", "-c", "make"}) {
		t.Fatalf("as the worker: %q", got)
	}
	got := shellArgv("echo \"$HOME\" ${#x}", "ann", "/home/ann/w", nil)
	if !slices.Equal(got[:6], []string{"sudo", "-n", "-H", "-u", "ann", "--"}) || !slices.Equal(got[7:11], []string{"worker", "here-shell", "--env-stdin", "/home/ann/w"}) {
		t.Fatalf("as ann: %q", got)
	}
	for _, w := range got {
		if strings.Contains(w, "$") {
			t.Fatalf("a word with $ for systemd-run to expand: %q", w)
		}
	}
	env := hereEnv([]string{"PATH=/usr/bin", "DBUS_SESSION_BUS_ADDRESS=x", "XDG_RUNTIME_DIR=/run/user/999", "TAKT_JOB_ID=j"}, "/home/ann", 123456, nil)
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "PATH=/home/ann/.local/bin:") || !strings.Contains(joined, "TAKT_JOB_ID=j") || strings.Contains(joined, "DBUS") || strings.Contains(joined, "/run/user/999") {
		t.Fatalf("env %q", env)
	}
	_ = exec.Command
	_ = filepath.Join
}
