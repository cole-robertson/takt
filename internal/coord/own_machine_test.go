package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// Before its own worker joined, the coordinator ran its machine's jobs
// itself, as "local". When that worker dials in, the machine becomes it:
// its jobs and settings move over, and it is marked the coordinator's.
func TestTheCoordinatorsOwnWorkerTakesOverLocal(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	_ = c.store.UpsertMachine(model.Machine{Name: legacyLocal, Online: true, Cores: 24, PausedSince: now})
	_ = c.store.SaveJob(model.Job{ID: "20261130-120000-aaaaaaaa", State: model.StateDone, Machine: legacyLocal,
		Command: "true", CreatedAt: now, EndedAt: now})

	linkWorker(t, c, "gpubox", false)
	if m, _, _ := c.store.GetMachine("gpubox"); m.Coordinator {
		t.Fatal("another machine's worker was taken for the coordinator's")
	}
	if _, ok, _ := c.store.GetMachine(legacyLocal); !ok {
		t.Fatal(`another machine's worker took over "local"`)
	}

	linkWorker(t, c, "workstation", true)
	if _, ok, _ := c.store.GetMachine(legacyLocal); ok {
		t.Fatal(`"local" is still there`)
	}
	m, _, _ := c.store.GetMachine("workstation")
	if !m.Coordinator || !m.Paused() {
		t.Fatalf("workstation: coordinator %v, paused %v", m.Coordinator, m.Paused())
	}
	if j, _, _ := c.store.GetJob("20261130-120000-aaaaaaaa"); j.Machine != "workstation" {
		t.Fatalf("its job is on %q", j.Machine)
	}
	if got := c.selfName(); got != "workstation" {
		t.Fatalf("--here runs on %q", got)
	}
}
