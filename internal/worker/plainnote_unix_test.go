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
