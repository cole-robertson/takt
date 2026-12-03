package main

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// takt status lists the caller's own jobs before anything else, and other
// people's by name and project, never their command lines.
func TestWriteStatusOwnJobsFirst(t *testing.T) {
	now := time.Now()
	st := model.StatusSummary{
		Machines: []model.MachineStatus{{Machine: model.Machine{Name: "box", OS: "linux", Arch: "amd64", Online: true, Cores: 8}}},
		Running: []model.Job{
			{ID: "mine-1", Kind: "go test", Command: "go test ./...", WorkDir: "/work/app/sub", State: model.StateRunning, Machine: "box", CreatedAt: now},
			{ID: "theirs-1", Kind: "rails test", Command: "bin/rails test SECRET=1", WorkDir: "/work/other", Project: "other", State: model.StateRunning, Machine: "box", Here: true},
		},
		Queued: []model.Job{
			{ID: "theirs-2", Kind: "cargo test", Command: "cargo test --secret", WorkDir: "/work/other", Project: "other", State: model.StateQueued},
		},
		Recent: []model.Job{
			{ID: "mine-0", Kind: "lint", WorkDir: "/work/app", State: model.StateDone, CreatedAt: now.Add(-time.Hour)},
		},
	}
	var b strings.Builder
	writeStatus(&b, st, model.Caller{Dir: "/work/app"}, now)
	out := b.String()
	if !strings.HasPrefix(out, "Your jobs (from /work/app)") {
		t.Fatalf("the caller's jobs aren't first:\n%s", out)
	}
	if i, j := strings.Index(out, "mine-1"), strings.Index(out, "mine-0"); i < 0 || j < i || j > strings.Index(out, "Machines") {
		t.Errorf("own jobs, running before ended, before the machines:\n%s", out)
	}
	for _, want := range []string{"theirs-1", "theirs-2", "other", "rails test", "cargo test"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SECRET") || strings.Contains(out, "--secret") {
		t.Errorf("shows another's command line:\n%s", out)
	}

	b.Reset()
	writeStatus(&b, st, model.Caller{Dir: "/work/empty"}, now)
	if !strings.HasPrefix(b.String(), "Your jobs (from /work/empty): none") {
		t.Errorf("no own jobs:\n%s", b.String())
	}
}

// takt run's first line names the job and how to wait for it.
func TestSubmittedLine(t *testing.T) {
	j := model.Job{ID: "20261203-1", Kind: "go test", State: model.StateQueued}
	if got := submittedLine(j, true); got != "takt: job 20261203-1 queued (go test); waiting here. Elsewhere: takt wait 20261203-1, or takt logs 20261203-1 --until <regex>" {
		t.Errorf("run: %s", got)
	}
	if got := submittedLine(j, false); got != "takt: job 20261203-1 queued (go test); takt wait 20261203-1 for its result, or takt logs 20261203-1 --until <regex>" {
		t.Errorf("detach: %s", got)
	}
}
