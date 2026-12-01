package coord

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// A job that ran in the per-user install when its machine moved to the
// system install is never just lost: stopped, it goes back to the queue on
// a new attempt, with no retry used; left running, it ends as lost saying
// so, and never runs a second time beside the one still going.
func TestJobsThatRanDuringTheMove(t *testing.T) {
	c, err := New(Config{StateDir: socketDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m := model.Machine{Name: "workstation"}
	for _, tc := range []struct {
		id, reason string
		state      model.JobState
	}{
		{"moved-requeue", worker.MovedRequeue + "; it runs again", model.StateQueued},
		{"moved-left", worker.MovedLeft + ": Takt doesn't follow it any more", model.StateLost},
	} {
		j := model.Job{ID: tc.id, State: model.StateRunning, Machine: m.Name, Here: true, Command: "python -m http.server", StartedAt: time.Now(), LogPath: t.TempDir() + "/log"}
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
		c.handleInfraFailure(j, m, tc.reason, 0)
		got, _, _ := c.store.GetJob(tc.id)
		if got.State != tc.state || !strings.Contains(got.Reason, "moved to Takt's system install") {
			t.Fatalf("%s: %s, %q", tc.id, got.State, got.Reason)
		}
		if got.Retries != 0 {
			t.Fatalf("%s used a retry", tc.id)
		}
		if tc.state == model.StateQueued && got.Attempt() != 1 {
			t.Fatalf("requeued on attempt %d, want a new one", got.Attempt())
		}
	}
}

// A state directory that moved keeps its database's old log paths: the
// coordinator points them at its own logs, or a job attached again after
// the move ends lost ("open log").
func TestLogsFollowAMovedStateDir(t *testing.T) {
	state := socketDir(t)
	c, err := New(Config{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	j := model.Job{ID: "moved-log", State: model.StateRunning, LogPath: "/home/someone/.local/state/takt/logs/moved-log.log"}
	if err := c.store.SaveJob(j); err != nil {
		t.Fatal(err)
	}
	c.Close()
	_ = os.WriteFile(filepath.Join(state, "logs", "moved-log.log"), []byte("moved\n"), 0o600) // moved with the state
	c, err = New(Config{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, _, _ := c.store.GetJob("moved-log")
	if got.LogPath != filepath.Join(state, "logs", "moved-log.log") {
		t.Fatalf("log path %q", got.LogPath)
	}
}
