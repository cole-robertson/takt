package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
	"takt.now/takt/internal/store"
)

// zapfast's "full checks before push" was submitted unsized, stored as an
// explicit 1 core / 512M, and so reserved one core while it used 7.5.
func TestUnsizedJobsStayUnsizedAndReserveWhatHistoryShows(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	for _, r := range []struct {
		dur     float64
		peak    int
		avg, pk float64
		outcome string
	}{{0.2, 40, 0, 0, "failed"}, {504, 11341, 7.5, 11.0, "done"}, {621, 13170, 7.4, 10.5, "done"}} {
		_ = c.store.RecordRun(store.Run{Project: "zapfast", Kind: "ZapFast: full checks before push", Machine: "gpubox", DurationSec: r.dur, PeakMemMB: r.peak, AvgCores: r.avg, PeakCores: r.pk, Outcome: r.outcome, At: now})
	}
	_ = c.store.UpsertMachine(model.Machine{Name: "spare"}) // offline: the job stays queued
	j, err := c.Submit(model.Job{Command: "true", Kind: "ZapFast: full checks before push", Project: "zapfast", PinMachine: "spare"})
	if err != nil {
		t.Fatal(err)
	}
	if j.Needs.Cores != 0 || j.Needs.MemMB != 0 {
		t.Fatalf("Submit filled in a size: %+v", j.Needs)
	}
	hist, _ := c.store.LoadHistoryStats()
	eff := sched.EffectiveNeeds(j, hist)
	// Memory covers the peak; cores cover the average (7.5) plus 25%, not the 11-core bursts.
	if eff.MemMB < 13170 || eff.Cores != 10 {
		t.Fatalf("reserved %dc/%dMB for a job that used 7.5 cores on average and up to 13.2G", eff.Cores, eff.MemMB)
	}
	// An explicit ask below what it uses is raised too.
	j.Needs = model.Needs{Cores: 1, MemMB: 512}
	if eff := sched.EffectiveNeeds(j, hist); eff.MemMB < 13170 || eff.Cores != 10 {
		t.Fatalf("explicit under-ask reserved %dc/%dMB", eff.Cores, eff.MemMB)
	}
	// Nothing known: the defaults, not 512M.
	if eff := sched.EffectiveNeeds(model.Job{Kind: "new thing"}, hist); eff.MemMB != sched.DefaultMemMB || eff.Cores != 1 {
		t.Fatalf("unknown job got %dc/%dMB", eff.Cores, eff.MemMB)
	}
}
