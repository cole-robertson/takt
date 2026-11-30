package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A P2 job that has waited AgeAfter queues as P1, ahead of newer checks;
// a P1 job never ages into P0.
func TestWaitingExplorationAgesOneClass(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{{Name: "box", OS: "linux", Cores: 4, MemTotalMB: 32768, MemAvailMB: 30000, Online: true}}
	explore := model.Job{ID: "explore", Priority: model.PriorityExplore, State: model.StateQueued, Needs: model.Needs{Cores: 4, MemMB: 1024}, CreatedAt: now.Add(-AgeAfter - time.Minute)}
	check := model.Job{ID: "check", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 4, MemMB: 1024}, CreatedAt: now}
	acts := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{check, explore}})
	if len(acts) == 0 || acts[0].JobID != "explore" {
		t.Fatalf("the aged P2 job didn't go first: %+v", acts)
	}
	explore.CreatedAt = now
	acts = Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{explore, check}})
	if len(acts) == 0 || acts[0].JobID != "check" {
		t.Fatalf("a fresh P2 job went before a check: %+v", acts)
	}
	old := model.Job{CreatedAt: now.Add(-24 * time.Hour), Priority: model.PriorityCheck}
	if queuePriority(old, now) != model.PriorityCheck {
		t.Fatal("a check aged into P0")
	}
}
