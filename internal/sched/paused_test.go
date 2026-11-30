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
	gpubox := &fleet[1]
	gpubox.AsleepSince, gpubox.Online = time.Time{}, true // awake, and emptier than workstation
	gpubox.PausedSince = now.Add(-10 * time.Minute)
	running := []model.Job{{ID: "already", Machine: "gpubox", State: model.StateRunning, Needs: model.Needs{Cores: 2, MemMB: 2048}}}
	actions := Plan(Snapshot{Now: now, Machines: fleet, Running: running, Queued: cwwJobs(now, 3)})
	for _, a := range actions {
		if a.Machine == "gpubox" {
			t.Fatalf("placed %s on paused gpubox: %+v", a.JobID, actions)
		}
	}
	if len(actions) != 3 {
		t.Fatalf("want all three on workstation, got %+v", actions)
	}
	if r := ExplainRefusal(*gpubox, MachineUsage{}, cwwJobs(now, 1)[0], model.Needs{Cores: 6, MemMB: 4096}, now); !strings.HasPrefix(r, "stopped since ") {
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
	// The workstation would have to overcommit; without pause this job waits for gpubox.
	running := []model.Job{{ID: "other", Machine: "workstation", State: model.StateRunning, Needs: model.Needs{Cores: 22, MemMB: 8192}}}
	actions := Plan(Snapshot{Now: now, Machines: fleet, Running: running, Queued: cwwJobs(now, 1)})
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "workstation" {
		t.Fatalf("expected the job to overcommit workstation rather than wait for paused gpubox, got %+v", actions)
	}
	// And a job only gpubox could ever run waits without a wake.
	gpu := model.Job{ID: "gpu", State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"gpu"}}, CreatedAt: now}
	if actions := Plan(Snapshot{Now: now, Machines: fleet, Queued: []model.Job{gpu}}); len(actions) != 0 {
		t.Fatalf("a gpu job woke or started on paused gpubox: %+v", actions)
	}
}
