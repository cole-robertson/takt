package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/container"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/store"
)

func composeJob(sidecarMB int, declared bool) model.Job {
	return model.Job{ID: "j", Kind: "rails test", Project: "chatwithwork", State: model.StateQueued, Priority: model.PriorityCheck,
		Needs:     model.Needs{Cores: 4, MemMB: 4096},
		Container: &model.Container{Compose: []string{".devcontainer/compose.yaml"}, Service: "app", SidecarMemMB: sidecarMB, SidecarsDeclared: declared},
		CreatedAt: time.Now()}
}

func TestSidecarsCountInTheReservation(t *testing.T) {
	// Undeclared Postgres, never measured: the default.
	n := EffectiveNeeds(composeJob(container.DefaultSidecarMemMB, false), nil)
	if n.MemMB != 4096+container.DefaultSidecarMemMB || n.SidecarMemMB != container.DefaultSidecarMemMB {
		t.Fatalf("got %d/%d", n.MemMB, n.SidecarMemMB)
	}
	// Measured at 1.6 GB: peak + 25%, rounded up to 256 MB.
	hist := map[string]model.HistoryStats{
		store.HistoryKey("rails test", "flow"): {Project: "chatwithwork", Kind: "rails test", Machine: "flow", SidecarPeakMB: 1600},
	}
	if n := EffectiveNeeds(composeJob(container.DefaultSidecarMemMB, false), hist); n.SidecarMemMB != 2048 || n.MemMB != 4096+2048 {
		t.Fatalf("learned: got %d/%d", n.MemMB, n.SidecarMemMB)
	}
	// Every sidecar declares a limit: that's the hard ceiling, measured or not.
	if n := EffectiveNeeds(composeJob(3072, true), hist); n.SidecarMemMB != 3072 {
		t.Fatalf("declared: got %d", n.SidecarMemMB)
	}
	// No compose, no sidecars.
	j := composeJob(0, false)
	j.Container.Compose = nil
	if n := EffectiveNeeds(j, nil); n.SidecarMemMB != 0 || n.MemMB != 4096 {
		t.Fatalf("no compose: got %d/%d", n.MemMB, n.SidecarMemMB)
	}
}

func TestSidecarsCanKeepAJobOffAMachine(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{{Name: "small", OS: "linux", Cores: 8, MemTotalMB: 16384, MemAvailMB: 6500, Online: true,
		Docker: &model.DockerEngine{CPUs: 8, MemMB: 16384, Compose: true}}}
	j := composeJob(4096, true) // 4 GB job + 4 GB declared sidecars > 6.5 GB free
	if actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{j}}); len(actions) != 0 {
		t.Fatalf("expected the sidecars to keep it waiting, got %+v", actions)
	}
}
