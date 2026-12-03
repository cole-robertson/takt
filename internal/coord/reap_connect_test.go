package coord

import (
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A machine that dials in (back from sleep, say) is swept at once: a run
// it kept for a job since moved elsewhere or cancelled stops then, not at
// the next sweep.
func TestAMachineIsReapedAsSoonAsItConnects(t *testing.T) {
	swept := make(chan []string, 4)
	c, err := New(Config{
		StateDir:     t.TempDir(),
		ReapInterval: time.Hour, // on, with no sweep of its own during the test
		ReapFn: func(ctx context.Context, m model.Machine, keep []string, grace time.Duration) ([]string, error) {
			if m.Name == "laptop" {
				swept <- append([]string(nil), keep...)
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.probeFn = idleProbe
	now := time.Now()
	for _, j := range []model.Job{
		{ID: "20261203-225000-aaaaaaaa", State: model.StateRunning, Machine: "laptop"},
		{ID: "20261203-225000-bbbbbbbb", State: model.StateCancelled, Machine: "laptop"},
		{ID: "20261203-225000-cccccccc", State: model.StateQueued, Requeues: 1}, // moved off it while it slept
	} {
		j.Command, j.Priority, j.CreatedAt = "true", model.PriorityCheck, now
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
	}
	linkWorker(t, c, "laptop", false)
	select {
	case keep := <-swept:
		if strings.Join(keep, ",") != "20261203-225000-aaaaaaaa-r0" {
			t.Fatalf("laptop keep list: %v", keep)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("laptop wasn't swept when it connected")
	}
}
