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

// A deploy restarted the worker during a --here job, whose runner ended
// without a result: Takt ran the whole job again from the start under the
// same id, repeating what it had done in the person's folder. It ends as
// lost instead, and its log and result say why; a job in its own checkout
// still gets its retry elsewhere.
func TestAHereJobIsNeverRerunAfterAnInfraFailure(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, name := range []string{"box", "other"} {
		m := model.Machine{Name: name, OS: "linux", Arch: "amd64", Cores: 12, MemTotalMB: 32768, MemAvailMB: 26000, Online: true, Features: []string{"docker"}}
		if err := c.store.UpsertMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	m := model.Machine{Name: "box"}
	logPath := filepath.Join(t.TempDir(), "job.log")
	here := model.Job{ID: "here-lane", Project: "bench", Kind: "lane", Command: "bin/bench lane", State: model.StateRunning, Here: true,
		Machine: "box", LogPath: logPath, Needs: model.Needs{Cores: 4, MemMB: 4096}, StartedAt: time.Now().Add(-26 * time.Minute)}
	if err := c.store.SaveJob(here); err != nil {
		t.Fatal(err)
	}
	c.handleInfraFailure(here, m, worker.RunnerGone, 2000)
	got, _, _ := c.store.GetJob(here.ID)
	if got.State != model.StateLost || got.Retries != 0 {
		t.Fatalf("--here job: state=%s retries=%d", got.State, got.Retries)
	}
	want := "the job's runner on box ended without a result (its worker restarted, or the runner was stopped); it was not rerun because --here jobs may have side effects; run it again yourself if that is safe"
	if got.Reason != want {
		t.Fatalf("reason %q", got.Reason)
	}
	if log, _ := os.ReadFile(logPath); !strings.Contains(string(log), "takt: "+want) {
		t.Fatalf("log %q", log)
	}

	shipped := model.Job{ID: "shipped", Project: "bench", Kind: "unit", Command: "go test ./...", State: model.StateRunning,
		Machine: "box", Needs: model.Needs{Cores: 1, MemMB: 512}, StartedAt: time.Now().Add(-time.Minute)}
	if err := c.store.SaveJob(shipped); err != nil {
		t.Fatal(err)
	}
	c.handleInfraFailure(shipped, m, worker.RunnerGone, 0)
	if got, _, _ := c.store.GetJob(shipped.ID); got.State != model.StateQueued || got.Retries != 1 {
		t.Fatalf("a shipped job wasn't retried: state=%s retries=%d reason=%q", got.State, got.Retries, got.Reason)
	}
}
