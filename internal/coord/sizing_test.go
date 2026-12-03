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

// Chat with Work names its test jobs by the files they run, so each name
// is new and got the flat 2G default, where Chrome and Rails need more.
// A name with no history is sized from the project's runs of the same
// command and features, conservatively, and its result says so.
func TestANewNameIsSizedFromSimilarJobs(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	sys := model.Job{Command: "bin/rails test test/system/a_test.rb", Needs: model.Needs{Features: []string{"browser"}}}
	fam := jobFamily(sys)
	if fam != "bin/rails test +browser" {
		t.Fatalf("family %q", fam)
	}
	if jobFamily(model.Job{Command: "$(weird)"}) != "" {
		t.Fatal("a family for a command Takt can't read")
	}
	for i, peak := range []int{3500, 4200, 3900, 5100} {
		_ = c.store.RecordRun(store.Run{Project: "chatwithwork", Kind: "Chat with Work: test file " + string(rune('a'+i)), Family: fam,
			Machine: "box", DurationSec: 60, PeakMemMB: peak, AvgCores: 3, PeakCores: 4, Outcome: "done", At: now})
	}
	// Unit tests share the command but not the browser: another family.
	_ = c.store.RecordRun(store.Run{Project: "chatwithwork", Kind: "Chat with Work: models", Family: "bin/rails test",
		Machine: "box", DurationSec: 20, PeakMemMB: 600, AvgCores: 1, Outcome: "done", At: now})
	_ = c.store.UpsertMachine(model.Machine{Name: "spare"}) // offline: the job stays queued
	j, err := c.Submit(model.Job{Command: "bin/rails test test/system/new_test.rb", Kind: "Chat with Work: test new_test.rb", Project: "chatwithwork",
		PinMachine: "spare", Needs: model.Needs{Features: []string{"browser"}}})
	if err != nil {
		t.Fatal(err)
	}
	if j.Family != fam {
		t.Fatalf("submitted with family %q", j.Family)
	}
	hist, _ := c.store.LoadHistoryStats()
	eff := sched.EffectiveNeeds(j, hist)
	if eff.MemMB < 5100 || eff.Cores < 3 {
		t.Fatalf("sized %dc/%dMB from runs that peaked at 5.1G on 3 cores", eff.Cores, eff.MemMB)
	}
	if from := sched.SizeOrigin(j, hist); from != "sized from 4 runs of similar bin/rails test +browser jobs" {
		t.Fatalf("origin %q", from)
	}
	j.ReservedMemMB, j.PeakMemMB, j.SizedFrom = eff.MemMB, 4000, sched.SizeOrigin(j, hist)
	if got := j.UsageSummary(); !strings.Contains(got, "(sized from 4 runs of similar bin/rails test +browser jobs)") {
		t.Fatalf("usage %q", got)
	}

	// Another project's, or one run alone, size nothing.
	other := j
	other.Project = "elsewhere"
	if m, _, _ := sched.SimilarNeeds(other, hist); m != 0 {
		t.Fatalf("another project's runs sized it: %d", m)
	}
	// Its own history wins once it has some.
	_ = c.store.RecordRun(store.Run{Project: "chatwithwork", Kind: j.Kind, Family: fam, Machine: "box", DurationSec: 60, PeakMemMB: 1000, AvgCores: 1, Outcome: "done", At: now})
	hist, _ = c.store.LoadHistoryStats()
	if from := sched.SizeOrigin(j, hist); from != "sized from its last run" {
		t.Fatalf("origin with its own run: %q", from)
	}
	// Small similar jobs never size it below the default.
	small := model.Job{Kind: "tiny new", Project: "chatwithwork", Family: "bin/rails test"}
	_ = c.store.RecordRun(store.Run{Project: "chatwithwork", Kind: "Chat with Work: models 2", Family: "bin/rails test",
		Machine: "box", DurationSec: 20, PeakMemMB: 500, AvgCores: 1, Outcome: "done", At: now})
	hist, _ = c.store.LoadHistoryStats()
	if eff := sched.EffectiveNeeds(small, hist); eff.MemMB != sched.DefaultMemMB {
		t.Fatalf("small similar jobs sized it at %dMB", eff.MemMB)
	}
}
