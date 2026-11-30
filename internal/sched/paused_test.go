package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestAPausedMachineTakesNoNewJobs(t *testing.T) {
	now := time.Now()
	fleet := wakeFleet(now)
	flow := &fleet[1]
	flow.AsleepSince, flow.Online = time.Time{}, true // awake, and emptier than chalk
	flow.PausedSince = now.Add(-10 * time.Minute)
	running := []model.Job{{ID: "already", Machine: "flow", State: model.StateRunning, Needs: model.Needs{Cores: 2, MemMB: 2048}}}
	actions := Plan(Snapshot{Now: now, Machines: fleet, Running: running, Queued: cwwJobs(now, 3)})
	for _, a := range actions {
		if a.Machine == "flow" {
			t.Fatalf("placed %s on paused flow: %+v", a.JobID, actions)
		}
	}
	if len(actions) != 3 {
		t.Fatalf("want all three on chalk, got %+v", actions)
	}
	if r := ExplainRefusal(*flow, MachineUsage{}, cwwJobs(now, 1)[0], model.Needs{Cores: 6, MemMB: 4096}, now); !strings.HasPrefix(r, "stopped since ") {
		t.Fatalf("refusal for a paused machine: %q", r)
	}
}

func TestAPausedMachineIsNeverWokenForWork(t *testing.T) {
	now := time.Now()
	fleet := wakeFleet(now)
	fleet[1].PausedSince = now.Add(-time.Hour) // asleep, auto-sleep on, and paused
	if WakeableForWork(fleet[1]) {
		t.Fatal("a paused machine counts as wakeable for work")
	}
	// Chalk would have to overcommit; without pause this job waits for flow.
	running := []model.Job{{ID: "other", Machine: "chalk", State: model.StateRunning, Needs: model.Needs{Cores: 22, MemMB: 8192}}}
	actions := Plan(Snapshot{Now: now, Machines: fleet, Running: running, Queued: cwwJobs(now, 1)})
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "chalk" {
		t.Fatalf("expected the job to overcommit chalk rather than wait for paused flow, got %+v", actions)
	}
	// And a job only flow could ever run waits without a wake.
	gpu := model.Job{ID: "gpu", State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"gpu"}}, CreatedAt: now}
	if actions := Plan(Snapshot{Now: now, Machines: fleet, Queued: []model.Job{gpu}}); len(actions) != 0 {
		t.Fatalf("a gpu job woke or started on paused flow: %+v", actions)
	}
}
