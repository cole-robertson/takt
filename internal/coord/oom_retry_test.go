package coord

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
	"takt.now/takt/internal/worker"
)

func TestHandleMemoryCapOOMAutoRetryAndRaiseLearnedSize(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	m := model.Machine{
		Name:       "gpubox",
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
	c.handleMemoryCapOOM(j, m, 6144, 6144, "killed: memory cap 6G reached", nil)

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
	c.handleMemoryCapOOM(got, m, 9216, 9216, "killed: memory cap 9G reached", nil)
	got2, _, _ := c.store.GetJob(j.ID)
	if got2.State != model.StateLost || got2.WasteCause != "infra" {
		t.Fatalf("expected StateLost+infra after second OOM, got state=%s waste=%q", got2.State, got2.WasteCause)
	}
}

// A job some of whose processes the kernel killed at its cap, while the
// job went on to end on its own.
func TestPartialOOMKillsRetryAFailedJobAndSizeUpAPassedOne(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m := model.Machine{Name: "box", OS: "linux", Arch: "amd64", Cores: 12, MemTotalMB: 32768, MemAvailMB: 26000, Online: true}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	start := func(id string) model.Job {
		j := model.Job{ID: id, Project: "app", Kind: "app tests", Command: "bin/test", State: model.StateRunning,
			Machine: "box", Needs: model.Needs{Cores: 4, MemMB: 4096}, StartedAt: time.Now().Add(-time.Minute)}
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
		return j
	}

	// Failed with two workers killed at the cap: retried once with 1.5x.
	j := start("partial-failed")
	c.completeJobExecution(context.Background(), j, m, worker.ExecResult{ExitCode: 137, PeakMemMB: 4096, OOMKills: 2,
		FailReason: "killed: memory cap 4G reached (2 processes killed)"}, 4096, logFile)
	got, _, _ := c.store.GetJob(j.ID)
	if got.State != model.StateQueued || got.Retries != 1 || got.Needs.MemMB != 6144 {
		t.Fatalf("not retried with more memory: state=%s retries=%d mem=%d reason=%q", got.State, got.Retries, got.Needs.MemMB, got.Reason)
	}

	// Passed anyway: it stays passed, says so, and its run counts as at
	// the cap, so the next one gets more than the 4G it asks.
	j = start("partial-passed")
	c.completeJobExecution(context.Background(), j, m, worker.ExecResult{ExitCode: 0, PeakMemMB: 3000, OOMKills: 1}, 4096, logFile)
	got, _, _ = c.store.GetJob(j.ID)
	if got.State != model.StateDone || got.OOMKills != 1 || got.PeakMemMB != 4096 {
		t.Fatalf("passed job: state=%s kills=%d peak=%d", got.State, got.OOMKills, got.PeakMemMB)
	}
	if s := got.UsageSummary(); !strings.Contains(s, "1 process killed at its memory cap") {
		t.Fatalf("result line doesn't say so: %q", s)
	}
	hist, err := c.store.LoadHistoryStats()
	if err != nil {
		t.Fatal(err)
	}
	next := model.Job{Project: "app", Kind: "app tests", Needs: model.Needs{Cores: 4, MemMB: 4096}}
	if n := sched.EffectiveNeeds(next, hist); n.MemMB <= 4096 {
		t.Fatalf("next run gets %dMB, no more than the cap it was killed at", n.MemMB)
	}
}

// A job the worker stopped stuck at its 2 GB default cap, none killed:
// a cap hit like any other, retried once with 1.5x and its run recorded
// at the cap.
func TestAJobStuckAtItsCapIsRetriedWithMore(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m := model.Machine{Name: "box", OS: "linux", Arch: "amd64", Cores: 12, MemTotalMB: 32768, MemAvailMB: 26000, Online: true}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	j := model.Job{ID: "stuck", Project: "lib", Kind: "lib tests", Command: "bin/test", State: model.StateRunning,
		Machine: "box", StartedAt: time.Now().Add(-12 * time.Minute)}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	reason := "killed: memory cap 2G reached (stuck at it, none killed; it asked for no --mem, so it got the 2 GB default; ask --mem 3G)"
	c.completeJobExecution(context.Background(), j, m, worker.ExecResult{ExitCode: 137, PeakMemMB: 2048, FailReason: reason}, 2048, logFile)
	got, _, _ := c.store.GetJob(j.ID)
	if got.State != model.StateQueued || got.Retries != 1 || got.Needs.MemMB != 3072 {
		t.Fatalf("not retried with more memory: state=%s retries=%d mem=%d", got.State, got.Retries, got.Needs.MemMB)
	}
	if !strings.Contains(got.Reason, "stuck at it") || !strings.Contains(got.Reason, "ask --mem 3G") {
		t.Fatalf("reason doesn't say it was stuck: %q", got.Reason)
	}
	hist, _ := c.store.LoadHistoryStats()
	if _, _, _, maxMem := sched.LearnedNeeds(got, hist); maxMem < 2048 {
		t.Fatalf("its run wasn't recorded at the cap: max %dMB", maxMem)
	}
	// The retry's cap is Takt's, not an ask: the worker isn't told it asked 3G.
	if origin, asked := memCapOrigin(got, 3072, hist); origin != "" || asked != 0 {
		t.Fatalf("retry origin %q %d", origin, asked)
	}
}

func TestMemCapOriginSaysHowAJobGotItsCap(t *testing.T) {
	none := map[string]model.HistoryStats{}
	if o, _ := memCapOrigin(model.Job{Kind: "t"}, sched.DefaultMemMB, none); o != worker.MemDefault {
		t.Fatalf("no --mem, no history: %q", o)
	}
	if o, asked := memCapOrigin(model.Job{Kind: "t", Needs: model.Needs{MemMB: 4096}}, 4096, none); o != worker.MemAsked || asked != 4096 {
		t.Fatalf("--mem 4G: %q %d", o, asked)
	}
	hist := map[string]model.HistoryStats{"t": {Kind: "t", PeakMemMB: 3000, P95MemMB: 3000, SizeRuns: 3}}
	if o, _ := memCapOrigin(model.Job{Kind: "t"}, 4096, hist); o != worker.MemLearned {
		t.Fatalf("no --mem, learned: %q", o)
	}
	// Clamped below the default to what a machine had free: say nothing.
	if o, _ := memCapOrigin(model.Job{Kind: "t"}, 1536, none); o != "" {
		t.Fatalf("clamped: %q", o)
	}
}
