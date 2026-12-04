package worker

import (
	"strings"
	"testing"
)

// A Windows machine without WSL says Linux jobs won't run there, as a note
// that holds nothing up, with the command that installs it.
func TestWSLMissingNote(t *testing.T) {
	n := wslMissingNote(wslHost{Exe: true})
	if !n.Info || n.Blocking || n.Detail != "WSL isn't installed: Linux jobs won't run here" || !strings.HasPrefix(n.Fix, "wsl --install --no-distribution") {
		t.Errorf("note: %+v", n)
	}
	// Right after setup, before the restart it asked for: the restart,
	// never the administrator's install command.
	n = wslMissingNote(wslHost{Exe: true, RestartPending: true})
	if !n.Info || !strings.Contains(n.Detail, "waits for the restart") || n.Fix != "restart Windows" {
		t.Errorf("before the restart: %+v", n)
	}
	// After it, with WSL's features on but WSL itself not updated in.
	n = wslMissingNote(wslHost{Exe: true, NeedsUpdate: true})
	if !strings.Contains(n.Detail, "needs an update") || !strings.HasPrefix(n.Fix, "wsl --update") {
		t.Errorf("needs its update: %+v", n)
	}
}

// The inbox wsl.exe, with WSL's features on and WSL not installed, asks to
// be updated (seen on a fresh Windows 11 after setup's restart).
func TestWSLNeedsUpdate(t *testing.T) {
	out := decodeWSLOutput([]byte("W\x00i\x00n\x00d\x00o\x00w\x00s\x00 \x00S\x00u\x00b\x00s\x00y\x00s\x00t\x00e\x00m\x00 \x00f\x00o\x00r\x00 \x00L\x00i\x00n\x00u\x00x\x00 \x00m\x00u\x00s\x00t\x00 \x00b\x00e\x00 \x00u\x00p\x00d\x00a\x00t\x00e\x00d\x00 \x00t\x00o\x00 \x00t\x00h\x00e\x00 \x00l\x00a\x00t\x00e\x00s\x00t\x00 \x00v\x00e\x00r\x00s\x00i\x00o\x00n\x00.\x00"))
	if !wslNeedsUpdate(out) {
		t.Errorf("not read as needing an update: %q", out)
	}
	if wslNeedsUpdate("Default Version: 2") || wslNeedsUpdate("Windows Subsystem for Linux is not installed.") {
		t.Error("read as needing an update")
	}
}
