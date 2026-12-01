package main

import (
	"strings"
	"testing"
)

// takt remove says what the machine's worker removes and what it keeps,
// with the commands that remove the rest.
func TestRemoveSaysWhatTheMachineKeeps(t *testing.T) {
	linux := removedMachineText("cloud-vm", "linux")
	for _, want := range []string{"removed cloud-vm", "slices", "images and volumes Takt made in Docker", "docker image prune -a and docker builder prune on cloud-vm"} {
		if !strings.Contains(linux, want) {
			t.Errorf("linux: missing %q in %q", want, linux)
		}
	}
	if mac := removedMachineText("build-mac", "darwin"); !strings.Contains(mac, "rm -rf ~/.tart on build-mac") {
		t.Errorf("mac: %q", mac)
	}
	if win := removedMachineText("win", "windows"); !strings.Contains(win, "Scheduled Task") || strings.Contains(win, "docker") {
		t.Errorf("windows: %q", win)
	}
}
