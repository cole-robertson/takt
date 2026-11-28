package coord

import (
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
		{
			cmd:  `mise x shellcheck@0.11.0 -- shellcheck script/takt-ci`,
			want: "shellcheck",
		},
		{
			cmd:  `bundle exec rspec spec/foo_spec.rb`,
			want: "rspec",
		},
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
				Name:       "local",
				Cores:      24,
				MemTotalMB: 61440,
				MemAvailMB: 30000,
				MemPSI:     0.5,
				Online:     true,
				Features:   []string{"linux", "local"},
			},
			ReservedCores: 8,
			ReservedMemMB: 14336,
		},
	}
	j := model.Job{
		ID:       "j1",
		Priority: model.PriorityCheck,
		Needs:    model.Needs{Cores: 2, MemMB: 4096, Features: []string{"local"}},
	}
	usage := map[string]sched.MachineUsage{"local": {Cores: 8, MemMB: 14336}}

	if got := explainWaitReason(j, ms, usage, nil, nil, true, now); got != "coordinator draining for restart" {
		t.Fatalf("expected draining reason, got %q", got)
	}
	ms[0].MemPSI = 14.0
	if got := explainWaitReason(j, ms, usage, nil, nil, false, now); got != "needs local (local: memory pressure 14%)" {
		t.Fatalf("expected memory pressure reason, got %q", got)
	}
}

func TestStatusAnswersDuringOrphanStartupSweep(t *testing.T) {
	stateDir := t.TempDir()
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	// Seed an orphaned queued job (dead PID) and a chain job whose predecessor failed.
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
	if err := c.store.SaveJob(model.Job{
		ID:        "pred-failed",
		Command:   "false",
		Kind:      "pred",
		State:     model.StateFailed,
		ExitCode:  1,
		CreatedAt: now,
		EndedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.store.SaveJob(model.Job{
		ID:         "chain-after-fail",
		Command:    "echo next",
		Kind:       "chain",
		State:      model.StateQueued,
		AfterJobID: "pred-failed",
		Detached:   true,
		CreatedAt:  now,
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
			j2, _, _ := c.store.GetJob("chain-after-fail")
			if j1.State == model.StateCancelled && j2.State == model.StateFailed {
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
		t.Fatalf("DEADLOCK: Status() hung during startup orphan/chain sweep")
	}
}

type contextDeadlineErr struct{}

func (contextDeadlineErr) Error() string { return "timed out waiting for startup sweep" }
