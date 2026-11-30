package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

func TestHandleMemoryCapOOMAutoRetryAndRaiseLearnedSize(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := model.Machine{
		Name:       "gpubox",
		SSHHost:    "gpubox.local",
		OS:         "linux",
		Arch:       "amd64",
		Cores:      12,
		MemTotalMB: 32768,
		MemAvailMB: 26000,
		Online:     true,
	}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}

	j := model.Job{
		ID:        "j-oom-1",
		Project:   "chatwithwork",
		Kind:      "cww-rest",
		Command:   "script/takt-ci rest",
		State:     model.StateRunning,
		Machine:   "gpubox",
		Needs:     model.Needs{Cores: 6, MemMB: 6144},
		StartedAt: time.Now().Add(-2 * time.Minute),
	}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}

	// First memory-cap OOM: automatically re-queued with 1.5x cap (9216 MB) and counted as infra.
	c.handleMemoryCapOOM(j, m, 6144, 6144, "killed: memory cap 6G reached")

	got, ok, err := c.store.GetJob(j.ID)
	if err != nil || !ok {
		t.Fatalf("get job: ok=%v err=%v", ok, err)
	}
	if got.State != model.StateQueued {
		t.Fatalf("expected re-queued after first OOM, got state=%s", got.State)
	}
	if got.Retries != 1 {
		t.Fatalf("expected retries=1, got %d", got.Retries)
	}
	if got.Needs.MemMB != 9216 {
		t.Fatalf("expected bumped cap 9216 MB (1.5x 6144), got %d", got.Needs.MemMB)
	}
	if got.WasteCause != "infra" {
		t.Fatalf("expected waste_cause=infra, got %q", got.WasteCause)
	}

	// Learned size in history must now be >= observed peak + 25% margin (>= 7680 MB).
	hist, err := c.store.LoadHistoryStats()
	if err != nil {
		t.Fatal(err)
	}
	learnedMem, _, _, maxMem := sched.LearnedNeeds(got, hist)
	if maxMem < 6144 || learnedMem < 7680 {
		t.Fatalf("expected learned size raised above 6144 peak + margin, got max=%d learned=%d", maxMem, learnedMem)
	}

	// Second memory-cap OOM on the same job: stops retrying and marks lost/infra (never fails the change).
	got.State = model.StateRunning
	_ = c.store.SaveJob(got)
	c.handleMemoryCapOOM(got, m, 9216, 9216, "killed: memory cap 9G reached")
	got2, _, _ := c.store.GetJob(j.ID)
	if got2.State != model.StateLost || got2.WasteCause != "infra" {
		t.Fatalf("expected StateLost+infra after second OOM, got state=%s waste=%q", got2.State, got2.WasteCause)
	}
}
