package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

// The fleet on 2026-11-30: chalk awake and half reserved, flow asleep with
// auto-sleep on.
func wakeFleet(now time.Time) []model.Machine {
	return []model.Machine{
		{Name: "chalk", SSHHost: "local", OS: "linux", Cores: 24, CPUUsePct: 5, MemTotalMB: 61440, MemAvailMB: 50000, Online: true, Features: []string{"linux", "local"}},
		{Name: "flow", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Features: []string{"linux", "gpu"},
			AutoSleep: true, AsleepSince: now.Add(-time.Hour), Power: &power.Info{Wakeable: true, CanSuspend: true}},
	}
}

func cwwJobs(now time.Time, n int) []model.Job {
	var jobs []model.Job
	for i := range n {
		jobs = append(jobs, model.Job{
			ID: "cww-" + string(rune('a'+i)), Kind: "cww-ci", Priority: model.PriorityCheck, State: model.StateQueued,
			Needs: model.Needs{Cores: 6, MemMB: 4096}, CreatedAt: now.Add(time.Duration(i) * time.Second),
		})
	}
	return jobs
}

func TestOvercommitWakesAnAsleepMachineInstead(t *testing.T) {
	now := time.Now()
	running := []model.Job{{ID: "other", Machine: "chalk", State: model.StateRunning, Needs: model.Needs{Cores: 12, MemMB: 8192}}}
	actions := Plan(Snapshot{Now: now, Machines: wakeFleet(now), Running: running, Queued: cwwJobs(now, 5)})
	got := map[string]Action{}
	for _, a := range actions {
		got[a.JobID] = a
	}
	// Two fit on chalk's free cores; two more fit flow outright, so they
	// wait for it; the fifth fits neither without overcommitting, so it
	// overcommits chalk, which the idle CPU allows.
	want := map[string]struct {
		kind    ActionKind
		machine string
	}{
		"cww-a": {ActionStart, "chalk"},
		"cww-b": {ActionStart, "chalk"},
		"cww-c": {ActionWait, "flow"},
		"cww-d": {ActionWait, "flow"},
		"cww-e": {ActionStart, "chalk"},
	}
	for id, w := range want {
		if a := got[id]; a.Kind != w.kind || a.Machine != w.machine {
			t.Fatalf("%s: want %s on %s, got %+v (all: %+v)", id, w.kind, w.machine, a, actions)
		}
	}
	if r := got["cww-c"].Reason; r != "waking flow (fits without overcommitting chalk)" {
		t.Fatalf("wait reason %q", r)
	}
}

func TestAJobThatFitsWithoutOvercommitNeverWaitsForAWake(t *testing.T) {
	now := time.Now()
	actions := Plan(Snapshot{Now: now, Machines: wakeFleet(now), Queued: cwwJobs(now, 1)})
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "chalk" {
		t.Fatalf("expected a start on chalk, got %+v", actions)
	}
}

func TestOvercommitAfterTheWakeDeadline(t *testing.T) {
	now := time.Now()
	running := []model.Job{{ID: "other", Machine: "chalk", State: model.StateRunning, Needs: model.Needs{Cores: 22, MemMB: 8192}}}
	snap := Snapshot{Now: now, Machines: wakeFleet(now), Running: running, Queued: cwwJobs(now, 1), WakeGaveUp: map[string]bool{"flow": true}}
	actions := Plan(snap)
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "chalk" {
		t.Fatalf("expected the job to overcommit chalk once flow missed its wake deadline, got %+v", actions)
	}
}

func TestOnlyAutoSleepMachinesThatCanWakeAreWaitedFor(t *testing.T) {
	now := time.Now()
	running := []model.Job{{ID: "other", Machine: "chalk", State: model.StateRunning, Needs: model.Needs{Cores: 22, MemMB: 8192}}}
	for name, change := range map[string]func(*model.Machine){
		"auto-sleep off": func(m *model.Machine) { m.AutoSleep = false },
		"no wake":        func(m *model.Machine) { m.Power = &power.Info{CanSuspend: true} },
		"missing gpu":    nil,
	} {
		machines := wakeFleet(now)
		jobs := cwwJobs(now, 1)
		if change != nil {
			change(&machines[1])
		} else {
			machines[0].Features = append(machines[0].Features, "gpu")
			machines[1].Features = []string{"linux"}
			jobs[0].Needs.Features = []string{"gpu"}
		}
		actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: jobs})
		if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "chalk" {
			t.Fatalf("%s: expected an overcommitted start on chalk, got %+v", name, actions)
		}
	}
}

func TestAJobNoAwakeMachineTakesSaysWhichMachineIsWaking(t *testing.T) {
	now := time.Now()
	machines := wakeFleet(now)
	machines[0].CPUUsePct = 90 // too busy to overcommit
	running := []model.Job{{ID: "other", Machine: "chalk", State: model.StateRunning, Needs: model.Needs{Cores: 22, MemMB: 8192}}}
	actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: cwwJobs(now, 1)})
	if len(actions) != 1 || actions[0].Kind != ActionWait || actions[0].Reason != "waking flow (no awake machine has room)" {
		t.Fatalf("got %+v", actions)
	}
}

func TestAHereJobNeverWaitsForAWake(t *testing.T) {
	now := time.Now()
	running := []model.Job{{ID: "other", Machine: "chalk", State: model.StateRunning, Needs: model.Needs{Cores: 22, MemMB: 8192}}}
	jobs := cwwJobs(now, 1)
	jobs[0].Here = true
	jobs[0].Needs.Features = []string{"local"}
	// Even if flow could run it, a --here job stays here.
	machines := wakeFleet(now)
	machines[1].Features = append(machines[1].Features, "local")
	actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: jobs})
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "chalk" {
		t.Fatalf("expected the --here job to overcommit chalk, got %+v", actions)
	}
}
