package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A job keeps off a machine it failed on only for a while: long enough for
// another machine to take it, never so long that it waits for good while
// that machine idles (jobs whose builds a worker update killed waited on
// an idle flow while chalk was at its two Windows VMs).
func TestATriedMachineIsAvoidedOnlyForAWhile(t *testing.T) {
	now := time.Now()
	flow := winHost("flow", "windows", "windows-vm", model.WindowsSetupFeature)
	job := model.Job{ID: "w", State: model.StateQueued, CreatedAt: now, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}},
		SnapshotRef: "s", WorkDir: "/w", TriedMachines: []string{"flow"}, TriedAt: now.Add(-time.Minute)}
	if MachineFitsStatic(flow, job, job.Needs, now) {
		t.Fatal("took the machine it just failed on")
	}
	job.TriedAt = now.Add(-TriedAvoidFor - time.Second)
	if !MachineFitsStatic(flow, job, job.Needs, now) {
		t.Fatalf("still avoided: %s", ExplainRefusal(flow, MachineUsage{}, job, job.Needs, now))
	}
	job.TriedAt = time.Time{} // failed before Takt kept the time
	if !MachineFitsStatic(flow, job, job.Needs, now) {
		t.Fatal("an old failure still avoided")
	}
}
