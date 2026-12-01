//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A Windows job's VM is booted by the coordinator, not by a runner, so the
// host writes the job's runtime directory itself, naming the coordinator:
// only that coordinator's reaper ever destroys the VM (a test coordinator on
// the same machine once took other coordinators' jobs for its own orphans).
func TestAJobVMBelongsToItsCoordinator(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := virsh
	var destroyed []string
	virsh = func(_ context.Context, args ...string) (string, error) {
		destroyed = append(destroyed, args...)
		return "", nil
	}
	defer func() { virsh = old }()
	const job = "20261201-101500-ab12cd34"
	rt := JobRuntimeDir(job, 0)
	_ = os.MkdirAll(rt, 0o700)
	raw, _ := json.Marshal(map[string]any{"job_id": job, "attempt": 0, "owner": "coord-a", "windows_vm": true})
	_ = os.WriteFile(filepath.Join(rt, "req.json"), raw, 0o600)
	if !OwnsJob(job, "coord-a") || OwnsJob(job, "coord-b") {
		t.Fatal("ownership")
	}
	StopWindowsVM(job, 0) // no VM runs; the runtime directory goes
	if _, err := os.Stat(rt); err == nil {
		t.Fatal("the runtime directory stayed")
	}
	if len(destroyed) != 4 || destroyed[0] != "destroy" || destroyed[1] != "takt-winvm-"+job+"-r0" || destroyed[3] != "takt-winsetup-"+job+"-r0" {
		t.Fatalf("virsh %v", destroyed)
	}
}
