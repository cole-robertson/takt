package main

import (
	"runtime"
	"strings"
)

// What a Mac does on its own once Takt is set up, said before it happens:
// macOS asks whether takt may find devices on local networks (with Don't
// Allow focused, and denying it keeps the Mac off its fleet), it notes
// that takt runs in the background, and the worker downloads VM images of
// tens of GB. A first install met all three unannounced. One short line
// each; takt.now/installing/#macos-notes says more.

// macFirstRunNotes are those notes for a Mac called name; system is a
// whole-machine install, whose macOS VMs don't run (Linux VM only).
func macFirstRunNotes(name string, system bool) []string {
	when := "at your login"
	downloads := "It downloads VM images in the background: Linux (about 3 GB), macOS (about 27 GB) and Xcode (about 71 GB). takt machine set " + name + " --macos off skips the macOS ones."
	if system {
		when = "at boot"
		downloads = "It downloads the Linux VM image (about 3 GB) in the background, for container jobs."
	}
	return []string{
		"When macOS asks whether \"takt\" may find devices on local networks, answer Allow.",
		"macOS will say \"takt\" can run in the background: those are Takt's services, which start " + when + ".",
		downloads,
	}
}

// sayMacNotes says them on a Mac, before Takt's services start.
func (w *wizard) sayMacNotes(name string) {
	if runtime.GOOS != "darwin" {
		return
	}
	for _, note := range macFirstRunNotes(name, w.system) {
		for i, line := range wrapLines(note, 76) {
			lead := "    "
			if i == 0 {
				lead = "  · "
			}
			w.say("%s", w.st.dim(lead+strings.TrimSpace(line)))
		}
	}
}
