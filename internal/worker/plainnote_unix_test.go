//go:build !windows

package worker

import (
	"strings"
	"testing"
)

// A Mac runs every --here job as a plain process, and its first job
// opened with "no systemd user session on this machine", which means
// nothing there. Only a Linux machine without one says it.
func TestPlainProcessNoteOnlyOnLinux(t *testing.T) {
	if got := plainProcessNote("darwin", 1280); got != "" {
		t.Errorf("a Mac: %q", got)
	}
	if got := plainProcessNote("linux", 1280); !strings.Contains(got, "no systemd user session") {
		t.Errorf("Linux: %q", got)
	}
	if got := plainProcessNote("linux", 0); got != "" {
		t.Errorf("no cap: %q", got)
	}
}

// A container job lost to a Linux VM that never answered said only that:
// it now names the VM's log and takt doctor.
func TestLinuxVMTimeoutSaysWhatToCheck(t *testing.T) {
	got := linuxVMTimeoutText("~/Library/Logs/takt-linux-vm.log")
	for _, want := range []string{"within 4 minutes", "~/Library/Logs/takt-linux-vm.log", "takt doctor", "nested virtualization"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q: %q", want, got)
		}
	}
}
