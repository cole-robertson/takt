package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/worker"
)

// takt system install's join, as root, teaches no coding agents: root has
// none of the person's, and teaching them there printed "coding agents:
// none found here" before the person's own line said it again.
func TestRootJoinTeachesNoAgents(t *testing.T) {
	args := rootJoinArgs("https://coord:7743", "", "sha256//K=", "tok", "box")
	if !slices.Contains(args, "--no-agents") || args[len(args)-1] != "box" {
		t.Errorf("join args: %q", args)
	}
}

// takt system repair, which the worker's service runs before each start,
// writes the container slice and its rule again only when they are missing
// or differ from this build's: an update that changed them repairs the
// machine, and an unchanged one touches nothing.
func TestContainersSliceStale(t *testing.T) {
	root := t.TempDir()
	sys := paths.System{Account: "takt"}
	if containersSliceStale(sys, root) {
		t.Fatal("no polkit here, yet stale")
	}
	rules := filepath.Join(root, "etc", "polkit-1", "rules.d")
	units := filepath.Join(root, "etc", "systemd", "system")
	for _, d := range []string{rules, units} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !containersSliceStale(sys, root) {
		t.Fatal("polkit and no slice, yet not stale")
	}
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(units, worker.ContainersSlice), worker.ContainersSliceUnit())
	write(filepath.Join(rules, "50-takt-containers.rules"), "an older build's rule")
	if !containersSliceStale(sys, root) {
		t.Fatal("an older build's rule, yet not stale")
	}
	write(filepath.Join(rules, "50-takt-containers.rules"), worker.PolkitRule("takt"))
	if containersSliceStale(sys, root) {
		t.Fatal("this build's slice and rule, yet stale")
	}
}
