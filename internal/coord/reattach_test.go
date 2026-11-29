package coord

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestDetachedJobsSurviveCoordinatorRestart(t *testing.T) {
	stateDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "takt")
	build := exec.Command("go", "build", "-o", binPath, "../../cmd/takt")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build takt binary: %v\n%s", err, string(out))
	}
	t.Setenv("TAKT_WORKER_BIN", binPath)

	c1, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	c1.StartLoops()

	// Job 1: runs ~3s across the coordinator restart (prints before and after).
	j1, err := c1.Submit(model.Job{
		Command:  "echo before-restart-1; sleep 3; echo after-restart-1",
		Kind:     "reattach-long",
		Priority: model.PriorityShip,
		Detached: true,
		NoCache:  true,
		Needs:    model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Job 2: finishes WHILE the coordinator is stopped (~1.5s total).
	j2, err := c1.Submit(model.Job{
		Command:  "echo before-restart-2; sleep 1.5; echo finished-while-down-2",
		Kind:     "reattach-short",
		Priority: model.PriorityShip,
		Detached: true,
		NoCache:  true,
		Needs:    model.Needs{Cores: 1, MemMB: 256},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wait until both jobs are running and have emitted their first line.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		g1, _, _ := c1.store.GetJob(j1.ID)
		g2, _, _ := c1.store.GetJob(j2.ID)
		b1, _ := os.ReadFile(g1.LogPath)
		b2, _ := os.ReadFile(g2.LogPath)
		if g1.State == model.StateRunning && g2.State == model.StateRunning &&
			strings.Contains(string(b1), "before-restart-1") &&
			strings.Contains(string(b2), "before-restart-2") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Simulate coordinator restart mid-run (no drain!).
	c1.Close()

	// Stay down for 2s so j2 finishes while the coordinator is completely down.
	time.Sleep(2 * time.Second)

	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.StartLoops()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	done1, err := c2.Wait(ctx, j1.ID)
	if err != nil {
		t.Fatalf("wait j1: %v", err)
	}
	done2, err := c2.Wait(ctx, j2.ID)
	if err != nil {
		t.Fatalf("wait j2: %v", err)
	}

	if done1.State != model.StateDone || done1.ExitCode != 0 {
		t.Fatalf("j1 expected done/0, got %s/%d (reason=%q)", done1.State, done1.ExitCode, done1.Reason)
	}
	if done2.State != model.StateDone || done2.ExitCode != 0 {
		t.Fatalf("j2 expected done/0, got %s/%d (reason=%q)", done2.State, done2.ExitCode, done2.Reason)
	}

	log1, _ := os.ReadFile(done1.LogPath)
	log2, _ := os.ReadFile(done2.LogPath)
	if !strings.Contains(string(log1), "before-restart-1") || !strings.Contains(string(log1), "after-restart-1") {
		t.Fatalf("j1 log incomplete: %q", string(log1))
	}
	if strings.Count(string(log1), "before-restart-1") != 1 {
		t.Fatalf("j1 log duplicated pre-restart output: %q", string(log1))
	}
	if !strings.Contains(string(log2), "before-restart-2") || !strings.Contains(string(log2), "finished-while-down-2") {
		t.Fatalf("j2 log incomplete: %q", string(log2))
	}
}
