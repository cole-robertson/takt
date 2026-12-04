package coord

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

func TestNormalizeKindAvoidsShellFragments(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{
			cmd:  `bash -lc 'export PATH="$(mise where ruby@4.0.9)/bin:$PATH" && bin/rails test test/models/chat_test.rb'`,
			want: "bin/rails test",
		},
		{
			cmd:  `export TEST_DATABASE=cww_test && bin/rails test`,
			want: "bin/rails test",
		},
		{
			cmd:  `bash /tmp/takt-123/job.sh /tmp/t26.sh`,
			want: "job.sh",
		},
		{
			cmd:  `cd ~/.cache/cww-foo && script/takt-ci rest`,
			want: "script/takt-ci rest",
		},
		{cmd: `bundle exec rspec spec/foo_spec.rb`, want: "bundle exec"},
		{cmd: `go test ./...`, want: "go test"},
		{cmd: `FOO=1 timeout 600 cargo test --all`, want: "cargo test"},
		{cmd: `sh -c "nice make"`, want: "make"},
		{cmd: `python3 tools/report.py --since 1d`, want: "python3"},
		{cmd: `$(which pytest) -q`, want: "job"},
		{cmd: ``, want: "job"},
	}
	for _, tc := range cases {
		if got := normalizeKind(tc.cmd); got != tc.want {
			t.Errorf("normalizeKind(%q) = %q, want %q", tc.cmd, got, tc.want)
		}
	}
}

func TestExplainWaitReasonDrainingAndRealChecks(t *testing.T) {
	now := time.Now()
	ms := []model.MachineStatus{
		{
			Machine: model.Machine{
				Name:       "workstation",
				Cores:      24,
				MemTotalMB: 61440,
				MemAvailMB: 30000,
				MemPSI:     0.5,
				Online:     true,
				Features:   []string{"linux"},
			},
			ReservedCores: 8,
			ReservedMemMB: 14336,
		},
	}
	j := model.Job{
		ID:       "j1",
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 2, MemMB: 4096, Features: []string{"on:workstation"}},
	}
	usage := map[string]sched.Usage{"workstation": {Cores: 8, MemMB: 14336}}

	if got := explainWaitReason(j, ms, usage, "", nil, true, now); got != "coordinator draining for restart" {
		t.Fatalf("expected draining reason, got %q", got)
	}
	ms[0].MemPSI = 14.0
	if got := explainWaitReason(j, ms, usage, "", nil, false, now); got != "waits for workstation: memory pressure 14%" {
		t.Fatalf("expected memory pressure reason, got %q", got)
	}
}

func TestStatusAnswersDuringOrphanStartupSweep(t *testing.T) {
	stateDir := socketDir(t)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	// Seed an orphaned queued job (dead PID).
	now := time.Now()
	if err := c.store.SaveJob(model.Job{
		ID:           "orphan-1",
		Command:      "echo orphan",
		Kind:         "orphan",
		State:        model.StateQueued,
		Detached:     false,
		SubmitterPID: 999999999,
		CreatedAt:    now,
	}); err != nil {
		t.Fatal(err)
	}
	c.StartLoops()
	c.triggerTick()

	done := make(chan error, 1)
	go func() {
		// Poll Status() repeatedly while the startup sweep runs; must never deadlock.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := c.Status(); err != nil {
				done <- err
				return
			}
			j1, _, _ := c.store.GetJob("orphan-1")
			if j1.State == model.StateCancelled {
				if j1.Reason != "its takt run ended" {
					done <- fmt.Errorf("reason %q", j1.Reason)
					return
				}
				done <- nil
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		done <- contextDeadlineErr{}
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("startup sweep / Status failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("DEADLOCK: Status() hung during startup orphan sweep")
	}
}

type contextDeadlineErr struct{}

func (contextDeadlineErr) Error() string { return "timed out waiting for startup sweep" }

func TestWaitSurvivesCoordinatorRestart(t *testing.T) {
	hostJobs(t)
	stateDir := socketDir(t)

	// Coordinator #1 starts draining so the submitted job stays queued across restart.
	c1, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatalf("New c1: %v", err)
	}
	_ = c1.AddMachine(model.Machine{Name: "workstation", Coordinator: true})
	c1.mu.Lock()
	c1.draining = true
	c1.mu.Unlock()

	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() { errCh1 <- c1.ServeUnix(ctx1) }()
	// Wait for socket to be ready.
	for i := 0; i < 40; i++ {
		if _, err := os.Stat(SocketPath(stateDir)); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	client := NewClient(stateDir)
	j, err := client.Submit(context.Background(), model.Job{
		Command:      "echo survived-restart",
		WorkDir:      t.TempDir(),
		Kind:         "restart-test",
		Detached:     false,
		SubmitterPID: os.Getpid(),
		Needs:        model.Needs{Cores: 1, MemMB: 128},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if j.State != model.StateQueued {
		t.Fatalf("expected queued while draining, got %s", j.State)
	}

	// Start waiting just like `takt run`.
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer waitCancel()
	waitCh := make(chan struct {
		job model.Job
		err error
	}, 1)
	go func() {
		done, werr := client.Wait(waitCtx, j.ID)
		waitCh <- struct {
			job model.Job
			err error
		}{done, werr}
	}()
	time.Sleep(150 * time.Millisecond)

	// Restart coordinator: stop c1, close DB, start c2 on the same stateDir.
	cancel1()
	<-errCh1
	c1.Close()

	c2, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatalf("New c2: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer func() {
		cancel2()
		c2.Close()
	}()
	go func() { _ = c2.ServeUnix(ctx2) }()
	linkWorker(t, c2, "workstation", true)

	select {
	case res := <-waitCh:
		if res.err != nil {
			t.Fatalf("Wait failed across coordinator restart: %v", res.err)
		}
		if res.job.State != model.StateDone || res.job.ExitCode != 0 {
			t.Fatalf("expected done exit 0 after restart, got state=%s exit=%d reason=%q", res.job.State, res.job.ExitCode, res.job.Reason)
		}
	case <-waitCtx.Done():
		t.Fatalf("timed out waiting for job across coordinator restart")
	}
}
