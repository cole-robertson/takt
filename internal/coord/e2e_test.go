package coord_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

func TestEndToEndTwoMachinesDedupeFailFastAndInfraRetry(t *testing.T) {
	stateDir := t.TempDir()
	c, err := coord.New(coord.Config{StateDir: stateDir})
	if err != nil {
		t.Fatalf("coord.New: %v", err)
	}
	defer c.Close()

	// Register two local machines (simulating a two-machine fleet).
	m1 := worker.Probe("worker-a", "local")
	m2 := worker.Probe("worker-b", "local")
	if err := c.AddMachine(m1); err != nil {
		t.Fatal(err)
	}
	if err := c.AddMachine(m2); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)

	client := coord.NewClient(stateDir)

	// 1. Submit two identical jobs concurrently -> second attaches via in-flight dedupe.
	j1, err := client.Submit(ctx, model.Job{
		Command:  "sleep 0.4 && echo hello-takt",
		Kind:     "echo-test",
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil {
		t.Fatalf("submit j1: %v", err)
	}
	j2, err := client.Submit(ctx, model.Job{
		Command:  "sleep 0.4 && echo hello-takt",
		Kind:     "echo-test",
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil {
		t.Fatalf("submit j2: %v", err)
	}
	if j2.AttachedTo != j1.ID {
		t.Fatalf("expected j2 to attach to j1 (%s), got AttachedTo=%q", j1.ID, j2.AttachedTo)
	}

	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	defer wcancel()
	d1, err := client.Wait(wctx, j1.ID)
	if err != nil || d1.State != model.StateDone {
		t.Fatalf("j1 did not finish done: err=%v job=%+v", err, d1)
	}
	d2, err := client.Wait(wctx, j2.ID)
	if err != nil || d2.State != model.StateDone {
		t.Fatalf("j2 did not finish done: err=%v job=%+v", err, d2)
	}

	// 2. Third identical submit hits short-TTL pass cache immediately.
	j3, err := client.Submit(ctx, model.Job{
		Command:  "sleep 0.4 && echo hello-takt",
		Kind:     "echo-test",
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil || j3.CachedFrom != j1.ID || j3.State != model.StateDone {
		t.Fatalf("expected pass cache hit from %s, got err=%v job=%+v", j1.ID, err, j3)
	}

	// 3. Group fail-fast: slow sibling is cancelled when fast sibling fails.
	slow, err := client.Submit(ctx, model.Job{
		Command:  "sleep 20",
		Kind:     "slow-half",
		GroupID:  "grp-1",
		FailFast: true,
		NoCache:  true,
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil {
		t.Fatal(err)
	}
	fastFail, err := client.Submit(ctx, model.Job{
		Command:  "sleep 0.2 && exit 1",
		Kind:     "fast-half",
		GroupID:  "grp-1",
		FailFast: true,
		NoCache:  true,
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Wait(wctx, fastFail.ID); err != nil {
		t.Fatal(err)
	}
	slowDone, err := client.Wait(wctx, slow.ID)
	if err != nil || slowDone.State != model.StateCancelled {
		t.Fatalf("expected slow sibling cancelled by fail-fast, got err=%v state=%s", err, slowDone.State)
	}

	// 4. Infrastructure failure retries automatically on a different machine.
	marker := filepath.Join(t.TempDir(), "once")
	retryJob, err := client.Submit(ctx, model.Job{
		Command:  "if [ ! -f " + marker + " ]; then touch " + marker + "; echo 'invalid session id'; exit 1; fi; echo ok",
		Kind:     "infra-retry-test",
		NoCache:  true,
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil {
		t.Fatal(err)
	}
	retried, err := client.Wait(wctx, retryJob.ID)
	if err != nil || retried.State != model.StateDone || retried.Retries != 1 {
		t.Fatalf("expected infra retry to succeed with retries=1, got err=%v job=%+v", err, retried)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker missing: %v", err)
	}
}
