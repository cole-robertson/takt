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
