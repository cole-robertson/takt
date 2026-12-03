package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

func actionFor(acts []Action, id string) (Action, bool) {
	for _, a := range acts {
		if a.JobID == id {
			return a, true
		}
	}
	return Action{}, false
}

// holdFleet is big, 62 GB with 40 GB of it held by a running job, and
// small, 16 GB and idle. A 28 GB job fits only big, and not now.
func holdFleet(now time.Time) ([]model.Machine, []model.Job) {
	machines := []model.Machine{
		{Name: "big", OS: "linux", Cores: 24, MemTotalMB: 63488, MemAvailMB: 22000, Online: true},
		{Name: "small", OS: "linux", Cores: 8, MemTotalMB: 16384, MemAvailMB: 15000, Online: true},
	}
	running := []model.Job{{ID: "r", Machine: "big", State: model.StateRunning, Needs: model.Needs{Cores: 8, MemMB: 40960}, StartedAt: now.Add(-time.Hour)}}
	return machines, running
}

func bigJob(now time.Time, waited time.Duration) model.Job {
	return model.Job{ID: "large", Kind: "app: system tests", Priority: model.PriorityShip, State: model.StateQueued,
		Needs: model.Needs{Cores: 4, MemMB: 28672}, CreatedAt: now.Add(-waited)}
}

func smallJob(id string, p model.Priority, created time.Time) model.Job {
	return model.Job{ID: id, Priority: p, State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 6144}, CreatedAt: created}
}

// A large job that has waited keeps the machine it fits: jobs behind it
// that would fill what frees up there run elsewhere or wait, and it starts
// once enough is free.
func TestLargeWaitingJobKeepsAMachine(t *testing.T) {
	now := time.Now()
	machines, running := holdFleet(now)
	large := bigJob(now, 5*time.Minute)
	// small has room for two of the three small jobs; the third fits only
	// big, which is kept.
	var queued []model.Job
	queued = append(queued, large)
	for _, id := range []string{"s1", "s2", "s3"} {
		queued = append(queued, smallJob(id, model.PriorityShip, now))
	}
	acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: queued})

	a, _ := actionFor(acts, "large")
	if a.Kind != ActionWait || a.Machine != "big" || !strings.HasPrefix(a.Reason, "next on big (waits for 28 GB and 4 cores") {
		t.Fatalf("the large job isn't next on big: %+v", a)
	}
	onSmall, keptAway := 0, 0
	for _, id := range []string{"s1", "s2", "s3"} {
		a, ok := actionFor(acts, id)
		switch {
		case ok && a.Kind == ActionStart && a.Machine == "small":
			onSmall++
		case ok && a.Kind == ActionStart:
			t.Fatalf("%s started on big, kept for the large job: %+v", id, a)
		case ok && a.Kind == ActionWait:
			if !strings.HasPrefix(a.Reason, "big is kept free for app: system tests (P0, needs 28 GB and 4 cores)") {
				t.Fatalf("%s waits for the wrong reason: %q", id, a.Reason)
			}
			keptAway++
		default:
			t.Fatalf("%s: no action, want a start on small or a wait: %+v", id, acts)
		}
	}
	if onSmall == 0 || keptAway == 0 {
		t.Fatalf("want small jobs on small and the rest kept off big, got %d on small, %d kept away: %+v", onSmall, keptAway, acts)
	}

	// Without the hold (it hasn't waited long enough) the small jobs take big.
	queued[0] = bigJob(now, time.Minute)
	acts = Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: queued})
	if a, ok := actionFor(acts, "large"); ok {
		t.Fatalf("a large job that waited a minute got %+v", a)
	}
	onBig := 0
	for _, a := range acts {
		if a.Kind == ActionStart && a.Machine == "big" {
			onBig++
		}
	}
	if onBig == 0 {
		t.Fatalf("no small job started on big before the hold: %+v", acts)
	}

	// The running job ends: the large job starts on big, and the hold is gone.
	machines[0].MemAvailMB = 60000
	queued[0] = large
	acts = Plan(Snapshot{Now: now, Machines: machines, Queued: queued})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionStart || a.Machine != "big" {
		t.Fatalf("the large job didn't start once big freed up: %+v", a)
	}
	for _, a := range acts {
		if a.Kind == ActionWait && strings.Contains(a.Reason, "kept free") {
			t.Fatalf("a hold outlived the job it was for: %+v", a)
		}
	}

	// Cancelled (no longer queued): nothing is kept for it.
	acts = Plan(Snapshot{Now: now, Machines: machines[:1], Running: running, Queued: queued[1:]})
	for _, a := range acts {
		if a.Kind != ActionStart || a.Machine != "big" {
			t.Fatalf("with the large job gone, %s didn't start on big: %+v", a.JobID, a)
		}
	}
}

// Only jobs queued behind the held one are kept off its machine: one of a
// higher class goes first, as one of the same class submitted earlier
// would have been placed first.
func TestHoldOrdersByPriorityThenAge(t *testing.T) {
	now := time.Now()
	machines, running := holdFleet(now)
	machines = machines[:1] // big only
	large := bigJob(now, 5*time.Minute)
	large.Priority = model.PriorityCheck

	cases := []struct {
		name  string
		job   model.Job
		start bool
	}{
		{"higher class", smallJob("hi", model.PriorityShip, now), true},
		{"same class, submitted earlier", smallJob("early", model.PriorityCheck, now.Add(-10*time.Minute)), true},
		{"same class, submitted later", smallJob("late", model.PriorityCheck, now), false},
		{"lower class", smallJob("lo", model.PriorityExplore, now), false},
	}
	for _, c := range cases {
		acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{large, c.job}})
		a, _ := actionFor(acts, c.job.ID)
		if started := a.Kind == ActionStart; started != c.start {
			t.Errorf("%s: started %v, want %v: %+v", c.name, started, c.start, acts)
		}
		if !c.start && !strings.Contains(a.Reason, "kept free for app: system tests (P1,") {
			t.Errorf("%s: reason %q", c.name, a.Reason)
		}
	}
}

// A job that fits beside what the held job needs still starts there: the
// machine isn't idled for nothing. Here the held job waits for GPU memory.
func TestHoldLetsInJobsThatLeaveItsNeedsFree(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{{Name: "gpu", OS: "linux", Cores: 24, MemTotalMB: 65536, MemAvailMB: 60000, Online: true,
		GPUs: []model.GPU{{Vendor: "nvidia", Driver: "nvidia", MemMB: 24576}}}}
	running := []model.Job{{ID: "r", Machine: "gpu", State: model.StateRunning, Needs: model.Needs{Cores: 2, MemMB: 2048, GPUMemMB: 20480}}}
	large := model.Job{ID: "large", Kind: "train", Priority: model.PriorityShip, State: model.StateQueued,
		Needs: model.Needs{Cores: 4, MemMB: 8192, GPUMemMB: 10240}, CreatedAt: now.Add(-5 * time.Minute)}
	cpu := smallJob("cpu", model.PriorityCheck, now)
	gpuSmall := smallJob("gpu-small", model.PriorityCheck, now)
	gpuSmall.Needs.GPUMemMB = 2048

	acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{large, cpu, gpuSmall}})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionWait || a.Machine != "gpu" {
		t.Fatalf("large: %+v", a)
	}
	if a, _ := actionFor(acts, "cpu"); a.Kind != ActionStart {
		t.Fatalf("a CPU job that leaves the GPU memory free didn't start: %+v", a)
	}
	if a, _ := actionFor(acts, "gpu-small"); a.Kind != ActionWait || !strings.Contains(a.Reason, "gpu is kept free for train") {
		t.Fatalf("a GPU job that takes the GPU memory the held job waits for: %+v", a)
	}
}

// Nothing is kept on a machine the job could never fit while what isn't
// Takt's holds on, nor for a request beyond every machine (clamped, it
// starts).
func TestNoHoldForAJobThatCanNeverFit(t *testing.T) {
	now := time.Now()
	// desk lacks less, but its memory is taken by something outside Takt:
	// no Takt job ending there frees 28 GB. big's Takt jobs do.
	machines := []model.Machine{
		{Name: "desk", OS: "linux", Cores: 24, MemTotalMB: 63488, MemAvailMB: 20000, Online: true},
		{Name: "big", OS: "linux", Cores: 24, MemTotalMB: 63488, MemAvailMB: 12000, Online: true},
	}
	running := []model.Job{{ID: "r", Machine: "big", State: model.StateRunning, Needs: model.Needs{Cores: 8, MemMB: 51200}}}
	acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{bigJob(now, 5*time.Minute), smallJob("s", model.PriorityCheck, now)}})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionWait || a.Machine != "big" {
		t.Fatalf("the large job doesn't keep big, where Takt's jobs free its room: %+v", acts)
	}
	if a, _ := actionFor(acts, "s"); a.Kind != ActionStart || a.Machine != "desk" {
		t.Fatalf("the small job didn't start on desk: %+v", acts)
	}

	// Asking more than any machine has: clamped and started, never held for.
	huge := bigJob(now, 5*time.Minute)
	huge.Needs.MemMB = 200000
	machines[0].MemAvailMB = 60000
	acts = Plan(Snapshot{Now: now, Machines: machines[:1], Queued: []model.Job{huge}})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionStart || a.ClampMemMB == 0 {
		t.Fatalf("an impossible request wasn't clamped and started: %+v", acts)
	}
}

// One job per machine: a second large job keeps another machine, or none.
func TestOneHoldPerMachine(t *testing.T) {
	now := time.Now()
	machines, running := holdFleet(now)
	machines = machines[:1]
	first := bigJob(now, 10*time.Minute)
	second := bigJob(now, 5*time.Minute)
	second.ID = "large2"
	acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{second, first}})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionWait || !strings.HasPrefix(a.Reason, "next on big") {
		t.Fatalf("the older large job isn't next: %+v", a)
	}
	if a, _ := actionFor(acts, "large2"); strings.HasPrefix(a.Reason, "next on") {
		t.Fatalf("two jobs keep big: %+v", acts)
	}
}

// A --here job keeps only its own machine, and a large job waiting for a
// machine Takt wakes waits for the wake, not a hold.
func TestHoldRespectsHereAndWake(t *testing.T) {
	now := time.Now()
	machines, running := holdFleet(now)
	machines[1].MemTotalMB, machines[1].MemAvailMB = 65536, 60000 // small could fit it, but it is pinned
	machines[0].Features = []string{"on:big"}
	here := bigJob(now, 5*time.Minute)
	here.Here = true
	here.Needs.Features = []string{"on:big"}
	acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{here}})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionWait || a.Machine != "big" {
		t.Fatalf("the --here job doesn't keep its own machine: %+v", acts)
	}

	// An asleep machine Takt may wake fits it: it waits for that.
	machines, running = holdFleet(now)
	machines[1] = model.Machine{Name: "sleeper", OS: "linux", Cores: 16, MemTotalMB: 65536, MemAvailMB: 60000,
		AutoSleep: true, AsleepSince: now.Add(-time.Hour), Power: &power.Info{Wakeable: true, CanSuspend: true}}
	acts = Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{bigJob(now, 5*time.Minute), smallJob("s", model.PriorityCheck, now)}})
	if a, _ := actionFor(acts, "large"); a.Kind != ActionWait || a.Machine != "sleeper" {
		t.Fatalf("the large job didn't wait for the machine being woken: %+v", acts)
	}
	if a, _ := actionFor(acts, "s"); a.Kind != ActionStart || a.Machine != "big" {
		t.Fatalf("big was kept while the large job waits for a wake: %+v", acts)
	}
}
