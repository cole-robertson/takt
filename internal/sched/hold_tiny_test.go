package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// Tiny jobs start on a machine kept for a large job, up to a small fixed
// room, so a screenshot or a quick check doesn't wait for it; past that
// room they wait, and a --here job is told it runs only there.
func TestTinyJobsStartOnAKeptMachineWithinARoom(t *testing.T) {
	now := time.Now()
	machines, running := holdFleet(now)
	machines[0].Features = []string{"big"}
	here := func(id string, n model.Needs) model.Job {
		n.Features = []string{"big"}
		return model.Job{ID: id, Here: true, Priority: model.PriorityCheck, State: model.StateQueued, Needs: n, CreatedAt: now}
	}
	tinyNeeds := model.Needs{Cores: 1, MemMB: 1024}
	queued := []model.Job{bigJob(now, 5*time.Minute), here("t1", tinyNeeds), here("t2", tinyNeeds), here("t3", tinyNeeds), here("mid", model.Needs{Cores: 2, MemMB: 4096})}
	acts := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: queued})

	if a, _ := actionFor(acts, "large"); a.Kind != ActionWait || a.Machine != "big" {
		t.Fatalf("the large job isn't kept big: %+v", a)
	}
	for _, id := range []string{"t1", "t2"} {
		if a, _ := actionFor(acts, id); a.Kind != ActionStart || a.Machine != "big" {
			t.Fatalf("tiny job %s didn't start on the kept machine: %+v", id, a)
		}
	}
	for _, id := range []string{"t3", "mid"} {
		a, _ := actionFor(acts, id)
		if a.Kind != ActionWait || !strings.HasSuffix(a.Reason, "it runs only there, so it starts once that job has") {
			t.Fatalf("%s should wait past the tiny room, as a --here job: %+v", id, a)
		}
	}

	// Tiny jobs already running there count against the room.
	running = append(running, model.Job{ID: "r1", Machine: "big", State: model.StateRunning, Needs: tinyNeeds, StartedAt: now},
		model.Job{ID: "r2", Machine: "big", State: model.StateRunning, Needs: tinyNeeds, StartedAt: now})
	acts = Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: queued[:2]})
	if a, _ := actionFor(acts, "t1"); a.Kind != ActionWait {
		t.Fatalf("a third tiny job started with the room taken: %+v", a)
	}

	// A kept job needing nearly the whole machine lets no tiny job in.
	whole := bigJob(now, 5*time.Minute)
	whole.Needs = model.Needs{Cores: 23, MemMB: 28672}
	acts = Plan(Snapshot{Now: now, Machines: machines, Running: running[:1], Queued: []model.Job{whole, here("t1", tinyNeeds)}})
	if a, _ := actionFor(acts, "t1"); a.Kind == ActionStart {
		t.Fatalf("a tiny job started beside a kept job that needs every core: %+v", a)
	}
}
