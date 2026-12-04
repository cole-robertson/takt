package main

import (
	"runtime"
	"strings"
)

// What a Mac does on its own once Takt is set up, said before it happens:
// macOS asks whether takt may find devices on local networks (with Don't
// Allow focused, and denying it keeps the Mac off its fleet), it notes
// that takt runs in the background, and the worker downloads VM images of
// tens of GB. A first install met all three unannounced.

// macFirstRunNotes are those notes for a Mac called name; system is a
// whole-machine install, whose macOS VMs don't run (Linux VM only).
func macFirstRunNotes(name string, system bool) []string {
	when := "at your login"
	downloads := "It downloads VM images in the background: the Linux VM (about 3 GB) for container jobs, " +
		"a macOS VM (about 27 GB) for macOS jobs, then one with Xcode (about 71 GB) for Xcode jobs. " +
		"Jobs that need one wait until it's in; takt machine set " + name + " --macos off skips the macOS ones."
	if system {
		when = "at boot"
		downloads = "It downloads the Linux VM image (about 3 GB) in the background, for container jobs, which wait until it's in."
	}
	return []string{
		"macOS asks whether \"takt\" may find devices on local networks: answer Allow, so this Mac reaches your fleet. " +
			"System Settings > Privacy & Security > Local Network changes it later, and takt doctor says when it's off.",
		"macOS says \"takt\" can run in the background: that is Takt's services, which start " + when + ". " +
			"System Settings > General > Login Items & Extensions lists them.",
		downloads,
	}
}

// sayMacNotes says them on a Mac, before Takt's services start.
func (w *wizard) sayMacNotes(name string) {
	if runtime.GOOS != "darwin" {
		return
	}
	w.say("\nOn this Mac:")
	for _, note := range macFirstRunNotes(name, w.system) {
		for i, line := range wrapLines(note, 72) {
			lead := "    "
			if i == 0 {
				lead = "  · "
			}
			w.say("%s", lead+strings.TrimSpace(line))
		}
	}
}
