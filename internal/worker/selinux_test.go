//go:build !windows

package worker

import (
	"slices"
	"testing"
)

// On a fresh Fedora (SELinux enforcing) every container job failed at
// once: the cache and the checkout are labelled var_t, which a container
// may not touch ("chown: /takt-cache: Permission denied", exit 126). Where
// SELinux is on, every folder Takt binds carries the shared relabel
// option, z: Z would lock out the other jobs sharing the cache and mirror.
func TestBindMountsAreRelabelledWhereSELinuxIsOn(t *testing.T) {
	was := selinuxEnabled
	defer func() { selinuxEnabled = was }()
	mounts := []string{
		"type=bind,src=/var/cache/takt/build/p/cache,dst=/takt-cache",
		"type=bind,src=/var/cache/takt/build/p/target,dst=/takt-target,readonly",
		"type=volume,src=takt-p-node_modules,dst=/w/node_modules",
		"type=tmpfs,dst=/tmp",
	}

	selinuxEnabled = func() bool { return false }
	off := mountArgs(mounts)
	want := []string{"--mount", mounts[0], "--mount", mounts[1], "--mount", mounts[2], "--mount", mounts[3]}
	if !slices.Equal(off, want) {
		t.Fatalf("without SELinux: %q", off)
	}
	if v := bindVolume("/var/cache/takt/worktrees/j", "/var/cache/takt/worktrees/j", false); v != "/var/cache/takt/worktrees/j:/var/cache/takt/worktrees/j" {
		t.Fatalf("without SELinux: %q", v)
	}
	if v := bindVolume("/m/objects", "/m/objects", true); v != "/m/objects:/m/objects:ro" {
		t.Fatalf("without SELinux, read-only: %q", v)
	}

	selinuxEnabled = func() bool { return true }
	on := mountArgs(mounts)
	want = []string{
		"-v", "/var/cache/takt/build/p/cache:/takt-cache:z",
		"-v", "/var/cache/takt/build/p/target:/takt-target:ro,z",
		"--mount", mounts[2], // a named volume is Docker's own, labelled already
		"--mount", mounts[3],
	}
	if !slices.Equal(on, want) {
		t.Fatalf("with SELinux: %q", on)
	}
	if v := bindVolume("/var/cache/takt/worktrees/j", "/var/cache/takt/worktrees/j", false); v != "/var/cache/takt/worktrees/j:/var/cache/takt/worktrees/j:z" {
		t.Fatalf("with SELinux: %q", v)
	}
	if v := bindVolume("/m/objects", "/m/objects", true); v != "/m/objects:/m/objects:ro,z" {
		t.Fatalf("with SELinux, read-only: %q", v)
	}
	// What -v can't say stays a --mount.
	odd := "type=bind,src=/a,dst=/b,bind-propagation=rslave"
	if got := mountArgs([]string{odd}); !slices.Equal(got, []string{"--mount", odd}) {
		t.Fatalf("%q", got)
	}
}
