package coord

import (
	"strings"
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

// A --here job that ran docker build measured only the docker client
// ("used 12M"): its run teaches sizing nothing, asks for no smaller --mem,
// and its result says its containers weren't counted.
func TestARunThatStartedContainersSizesNothing(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	for i, containers := range []bool{true, true, true, true, false} {
		kind := "image build"
		if !containers {
			kind = "plain build"
		}
		j := model.Job{ID: "20261203-12000" + string(rune('0'+i)) + "-abcdef01", Kind: kind, Project: "app", State: model.StateRunning,
			Needs: model.Needs{MemMB: 4096}, RanContainers: containers, StartedAt: now.Add(-time.Minute)}
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
		c.finishJob(j.ID, model.StateDone, 0, 12, 0.1, 0.3, "", "", model.Machine{Name: "box"})
		done, _, _ := c.store.GetJob(j.ID)
		if containers && done.SizingHint != "" {
			t.Fatalf("a hint from the docker client's 12M: %q", done.SizingHint)
		}
		if got := done.UsageSummary(); containers != strings.Contains(got, "not counting the containers it started") {
			t.Fatalf("usage %q", got)
		}
	}
	hist, _ := c.store.LoadHistoryStats()
	if learned, cores, _, _ := sched.LearnedNeeds(model.Job{Kind: "image build", Project: "app"}, hist); learned != 0 || cores != 0 {
		t.Fatalf("learned %dMB, %d cores from the docker client", learned, cores)
	}
	if learned, _, _, _ := sched.LearnedNeeds(model.Job{Kind: "plain build", Project: "app"}, hist); learned == 0 {
		t.Fatal("a plain run taught nothing")
	}
}
