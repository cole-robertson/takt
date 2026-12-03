package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A --here job whose containers ran in its own slice had them measured
// with it: its result says its use includes them, not that it leaves them
// out, and its run sizes the next one.
func TestAHereJobsCountedContainersAreInItsResultAndSize(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	j := model.Job{ID: "20261203-130000-abcdef01", Kind: "bench lane", Project: "bench", State: model.StateRunning, Here: true,
		Needs: model.Needs{MemMB: 14336}, RanContainers: true, ContainersCounted: true, StartedAt: now.Add(-time.Minute)}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	c.finishJob(j.ID, model.StateDone, 0, 6144, 3.5, 4, "", "", model.Machine{Name: "box"})
	done, _, _ := c.store.GetJob(j.ID)
	if got := done.UsageSummary(); !strings.Contains(got, "used 6G of 14G asked (with the containers it started)") {
		t.Fatalf("usage %q", got)
	}
	hist, _ := c.store.LoadHistoryStats()
	if learned, _, _, _ := sched.LearnedNeeds(model.Job{Kind: "bench lane", Project: "bench"}, hist); learned == 0 {
		t.Fatal("a run with its containers measured taught nothing")
	}
}
