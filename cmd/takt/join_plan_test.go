package main

import (
	"strings"
	"testing"

	"takt.now/takt/internal/coord"
)

// A Mac installs per user unless the join says --whole-machine; the line
// carries what was asked.
func TestPlanJoinWholeMachine(t *testing.T) {
	lines := coord.JoinLines{Sh: "curl -fsSk --pinnedpubkey 'sha256//x' https://workstation.local:7743/install | sh -s -- --token tkj_1"}
	p, err := planJoin("darwin", lines, "mac", false, false, false)
	if err != nil || strings.Contains(p.install, "--whole-machine") || strings.Contains(p.install, "--user") {
		t.Fatalf("default: %q %v", p.install, err)
	}
	p, _ = planJoin("darwin", lines, "mac", false, false, true)
	if !strings.HasSuffix(p.install, " --whole-machine") {
		t.Fatalf("whole machine: %q", p.install)
	}
}
