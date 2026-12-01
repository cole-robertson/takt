package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A cloud VM showed the desktop's advice: the Interactive-mode setup at
// join, in takt machines and as a big box on the dashboard. Nobody sits at
// it, so it gets none; a machine someone sits at still does.
func TestNobodyAtAMachineGetsNoInteractiveSetupAdvice(t *testing.T) {
	fakeInteractive(t, false)
	old := nobodyAtIt
	t.Cleanup(func() {
		nobodyAtIt = old
		console.Lock()
		console.at = time.Time{}
		console.Unlock()
	})
	setNobody := func(v bool) {
		nobodyAtIt = func() bool { return v }
		console.Lock()
		console.at = time.Time{}
		console.Unlock()
	}

	setNobody(false)
	if hint := ContainersSetupHint(); !strings.Contains(hint, "setup-interactive") {
		t.Fatalf("a desktop lost its setup hint: %q", hint)
	}
	setNobody(true)
	if hint := ContainersSetupHint(); hint != "" {
		t.Fatalf("a cloud VM got the setup hint: %q", hint)
	}
}

// What says someone sits at a Linux machine: a connected display, or a
// login at its seat (an SSH login has none).
func TestDisplaysAndSeatsSaySomeoneSitsThere(t *testing.T) {
	drm := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(drm, "card0-HDMI-A-1", "status"), "disconnected\n")
	if displayConnected(drm) {
		t.Fatal("a disconnected connector counted as a display")
	}
	write(filepath.Join(drm, "card0-DP-1", "status"), "connected\n")
	if !displayConnected(drm) {
		t.Fatal("a connected monitor didn't count")
	}

	sessions := t.TempDir()
	write(filepath.Join(sessions, "3"), "UID=1000\nTYPE=tty\nREMOTE=1\nSERVICE=sshd\n")
	if seatedSession(sessions) {
		t.Fatal("an SSH login counted as someone at the machine")
	}
	write(filepath.Join(sessions, "2"), "UID=1000\nTYPE=wayland\nSEAT=seat0\n")
	if !seatedSession(sessions) {
		t.Fatal("a login at seat0 didn't count")
	}
}
