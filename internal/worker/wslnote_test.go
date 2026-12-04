package worker

import (
	"strings"
	"testing"
)

// A Windows machine without WSL says Linux jobs won't run there, as a note
// that holds nothing up, with the command that installs it.
func TestWSLMissingNote(t *testing.T) {
	n := wslMissingNote()
	if !n.Info || n.Blocking || n.Detail != "WSL isn't installed: Linux jobs won't run here" || !strings.HasPrefix(n.Fix, "wsl --install --no-distribution") {
		t.Errorf("note: %+v", n)
	}
}
