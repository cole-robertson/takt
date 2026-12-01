package sched

import (
	"testing"

	"takt.now/takt/internal/model"
)

// A job attached to an identical run shares that run: it holds no room on
// the machine, or the fleet would look fuller than it is.
func TestUsageLeavesOutAttachedJobs(t *testing.T) {
	m := model.Machine{Name: "workstation", Cores: 16, MemTotalMB: 32768}
	running := []model.Job{
		{ID: "orig", State: model.StateRunning, Machine: "workstation", Kind: "render", Needs: model.Needs{Cores: 4, MemMB: 4096}},
		{ID: "dup", State: model.StateRunning, Machine: "workstation", Kind: "render", AttachedTo: "orig", Needs: model.Needs{Cores: 4, MemMB: 4096}},
	}
	u := UsageOf([]model.Machine{m}, running, nil)["workstation"]
	if u.Jobs != 1 || u.Cores != 4 || u.MemMB != 4096 {
		t.Fatalf("usage %+v", u)
	}
}
