package worker

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// A --here job on Windows runs in a Job Object capped at its memory: one
// that asks for more is stopped there and ends as a cap hit, as on Linux
// and a Mac. (In a Windows VM on flow, a 600 MB allocation under a 256M cap
// was stopped within 1.5 s, its Job Object's peak read 670M.)
func TestExecHereStopsAJobAtItsJobObjectCap(t *testing.T) {
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "here-cap-test",
		Command: `powershell -NoProfile -NonInteractive -Command "$b = New-Object byte[] (600MB); [Array]::Clear($b, 0, $b.Length); Start-Sleep 30; 'survived'"`,
		WorkDir: t.TempDir(), MemMB: 256, TimeoutSec: 120}, &out)
	t.Logf("result %+v\n%s", res, out.String())
	if res.ExitCode != 137 || !strings.HasPrefix(res.FailReason, "killed: memory cap 256M reached (") || res.OOMKills != 1 {
		t.Fatalf("got %+v", res)
	}
	if strings.Contains(out.String(), "survived") || !strings.Contains(out.String(), "hit its memory cap (256M)") {
		t.Fatalf("log %q", out.String())
	}
}

// Under its cap, the same job runs to the end.
func TestExecHereRunsAJobUnderItsJobObjectCap(t *testing.T) {
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "here-cap-ok-test", Command: `echo fine`,
		WorkDir: t.TempDir(), MemMB: 256, TimeoutSec: 60}, &out)
	if res.ExitCode != 0 || res.FailReason != "" || !strings.Contains(out.String(), "fine") {
		t.Fatalf("got %+v: %s", res, out.String())
	}
}
