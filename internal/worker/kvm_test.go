package worker

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A job that asks for kvm gets /dev/kvm and the group that owns it (it
// runs as a non-root user), or its VMs fall back to emulation; a job that
// didn't ask gets neither, nor one placed where the device isn't.
func TestKVMRunArgs(t *testing.T) {
	dev := filepath.Join(t.TempDir(), "kvm")
	if err := os.WriteFile(dev, nil, 0o660); err != nil {
		t.Fatal(err)
	}
	gids := func(paths ...string) []int {
		if !slices.Equal(paths, []string{dev}) {
			t.Fatalf("groups of %q", paths)
		}
		return []int{78}
	}
	if got := kvmRunArgs([]string{"kvm"}, dev, gids); !slices.Equal(got, []string{"--device", dev, "--group-add", "78"}) {
		t.Fatalf("kvm job: %q", got)
	}
	if got := kvmRunArgs([]string{"cuda"}, dev, gids); got != nil {
		t.Fatalf("no kvm asked: %q", got)
	}
	if got := kvmRunArgs([]string{"kvm"}, dev+"-gone", gids); got != nil {
		t.Fatalf("no device: %q", got)
	}
}
