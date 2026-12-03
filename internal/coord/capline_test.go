package coord

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// A job stopped at its cap says so in one line of its log, naming the cap
// and what comes next, and its retry and its end say it the same way:
// never a count of killed processes, never an infra failure.
func TestACapHitIsOneLineNamingTheCap(t *testing.T) {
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
	j := model.Job{ID: "cap-line", Project: "app", Kind: "suite", Command: "bin/test", State: model.StateRunning,
		Machine: "box", Needs: model.Needs{Cores: 1, MemMB: 3072}, StartedAt: time.Now().Add(-time.Minute)}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	c.completeJobExecution(context.Background(), j, m, worker.ExecResult{ExitCode: 137, PeakMemMB: 3072, OOMKills: 4,
		FailReason: "killed: memory cap 3G reached"}, 3072, logFile)
	got, _, _ := c.store.GetJob(j.ID)
	if got.State != model.StateQueued || got.Reason != "retrying with 4.5G after it was stopped at its 3G memory cap" {
		t.Fatalf("retry: state=%s reason=%q", got.State, got.Reason)
	}

	// Its retry is stopped too, with its runner lost on the way: still the
	// cap, never an infra failure.
	got.State, got.Machine, got.StartedAt = model.StateRunning, "box", time.Now().Add(-time.Minute)
	_ = c.store.SaveJob(got)
	c.completeJobExecution(context.Background(), got, m, worker.ExecResult{ExitCode: 1, OOMKills: 294,
		InfraError: "detached worker exited without result"}, 4608, logFile)
	end, _, _ := c.store.GetJob(j.ID)
	if end.State != model.StateLost || end.Reason != "stopped at its 4.5G memory cap; it was retried once already, so ask for more with --mem" {
		t.Fatalf("end: state=%s reason=%q", end.State, end.Reason)
	}
	if s := end.UsageSummary(); strings.Contains(s, "killed") {
		t.Fatalf("result counts kills: %q", s)
	}
	log, _ := os.ReadFile(logFile.Name())
	want := "\ntakt: stopped at its 3G memory cap; retrying with 4.5G\n\ntakt: stopped at its 4.5G memory cap; it was retried once already, so ask for more with --mem\n"
	if string(log) != want {
		t.Fatalf("log %q, want %q", log, want)
	}
}

func TestCapStoppedWordsACapHit(t *testing.T) {
	for in, want := range map[string]string{
		"killed: memory cap 3G reached":                                          "stopped at its 3G memory cap",
		"killed: memory cap 2G reached (stuck at it, none killed)":               "stopped at its 2G memory cap (stuck at it, none killed)",
		"killed: memory cap 512M reached (the job and its containers used 700M)": "stopped at its 512M memory cap (the job and its containers used 700M)",
		"exit 1": "exit 1",
	} {
		if got := worker.CapStopped(in); got != want {
			t.Errorf("CapStopped(%q) = %q, want %q", in, got, want)
		}
	}
}
