//go:build linux

package sysinstall

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
)

// Without polkit, setup said "polkit isn't installed: restarting Takt's
// services needs sudo", a note with nothing to do. It says nothing, and
// writes the rule where polkit is.
func TestPolkitRuleOnlyWherePolkitIs(t *testing.T) {
	sys := paths.SystemLayout("linux")
	sys.Users = []string{"ann"}
	missing := filepath.Join(t.TempDir(), "polkit-1", "rules.d", "50-takt.rules")
	if err := writePolkitAt(missing, sys); err != nil {
		t.Fatalf("no polkit: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(missing)); err == nil {
		t.Fatal("made polkit's folders")
	}
	root := t.TempDir()
	rule := filepath.Join(root, "rules.d", "50-takt.rules")
	if err := writePolkitAt(rule, sys); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(rule); !strings.Contains(string(data), "ann") {
		t.Fatalf("rule: %s", data)
	}
}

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
