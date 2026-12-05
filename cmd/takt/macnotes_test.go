package main

import (
	"strings"
	"testing"
)

// A Mac's first install met macOS's local network prompt (Don't Allow
// focused), its background notice and tens of GB of downloads, none of
// them announced. The wizard says each before the services start, in one
// short line: what to answer and how to skip the macOS images.
func TestMacFirstRunNotes(t *testing.T) {
	notes := macFirstRunNotes("studio", false)
	text := strings.Join(notes, "\n")
	for _, want := range []string{"answer Allow", "can run in the background", "at your login", "about 3 GB", "about 27 GB", "about 71 GB", "takt machine set studio --macos off"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, n := range notes {
		if len(n) > 180 {
			t.Errorf("a note longer than two lines: %q", n)
		}
	}
	whole := strings.Join(macFirstRunNotes("studio", true), "\n")
	if strings.Contains(whole, "27 GB") || !strings.Contains(whole, "about 3 GB") || !strings.Contains(whole, "at boot") {
		t.Errorf("whole machine (Linux VM only):\n%s", whole)
	}
	if strings.Contains(text+whole, "—") {
		t.Error("an em dash")
	}
}
