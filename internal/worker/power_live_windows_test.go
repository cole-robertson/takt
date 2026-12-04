package worker

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// TestPowerLive reads this Windows machine's idle sleep for real, and
// checks that a job holds Windows awake while it runs: the job itself asks
// powercfg /requests (which needs an administrator) for the worker's power
// request. It runs only when asked (TAKT_POWER_LIVE=1, e.g. in a fresh
// Windows VM through Takt).
func TestPowerLive(t *testing.T) {
	if os.Getenv("TAKT_POWER_LIVE") == "" {
		t.Skip("set TAKT_POWER_LIVE=1 to read this machine's power settings")
	}
	t.Setenv(ephemeralEnv, "") // read it as a machine, not a job's VM
	secs, ok := idleSleepAC()
	t.Logf("idle sleep on mains power: %d s (read: %v)", secs, ok)
	if !ok {
		t.Error("Windows didn't say its idle sleep")
	}
	for _, n := range windowsIdleSleepNote() {
		t.Logf("note: %s: %s (fix: %s)", n.What, n.Detail, n.Fix)
	}
	if n := windowsIdleSleepNote(); (secs > 0) != (len(n) == 1) {
		t.Errorf("idle sleep %d s, notes %+v", secs, n)
	}
	var out bytes.Buffer
	start := time.Now()
	res := RunExec(context.Background(), ExecRequest{
		JobID:    "power-live",
		Command:  `powercfg /requests`,
		WorkDir:  t.TempDir(),
		Priority: model.PriorityCheck,
	}, &out)
	t.Logf("a --here job (%s, exit %d):\n%s", time.Since(start).Round(time.Millisecond), res.ExitCode, out.String())
	sys := out.String()
	if i := strings.Index(sys, "SYSTEM:"); i >= 0 {
		sys = sys[i:]
		if j := strings.Index(sys, "AWAYMODE:"); j >= 0 {
			sys = sys[:j]
		}
	}
	if !strings.Contains(strings.ToLower(sys), "worker.test.exe") {
		t.Errorf("no SYSTEM power request of this process while its job ran:\n%s", out.String())
	}
	if awakeHolders() != 0 {
		t.Errorf("the hold outlived the job: %d holders", awakeHolders())
	}
}
