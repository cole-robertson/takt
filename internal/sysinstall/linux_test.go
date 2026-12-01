//go:build linux

package sysinstall

import (
	"slices"
	"testing"

	"takt.now/takt/internal/paths"
)

// Each person writes the programs and the builds (what is made there later
// too, through default ACLs), and reads the worker's config.
func TestACLArgs(t *testing.T) {
	sys := paths.SystemLayout("linux")
	got := aclArgs(sys, "ann")
	want := [][]string{
		{"-R", "-m", "u:ann:rwX", "-m", "d:u:ann:rwX", "/usr/local/lib/takt"},
		{"-R", "-m", "u:ann:rwX", "-m", "d:u:ann:rwX", "/var/lib/takt/builds"},
		{"-m", "u:ann:r", "/var/lib/takt/state/worker.json"},
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("%q", got)
	}
}
