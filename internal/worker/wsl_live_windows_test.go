package worker

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

// TestWSLHostLive reads this Windows machine's WSL for real, as the worker
// does, and checks what the setting would say. It runs only when asked
// (TAKT_WSL_LIVE=1, e.g. in a fresh Windows VM through Takt), since what it
// finds depends on the machine; TAKT_WSL_LIVE_EXPECT names what should be
// missing, or "none".
func TestWSLHostLive(t *testing.T) {
	if os.Getenv("TAKT_WSL_LIVE") == "" {
		t.Skip("set TAKT_WSL_LIVE=1 to read this machine's WSL")
	}
	t.Setenv(ephemeralEnv, "") // a Windows job's VM is where this runs; read it as a machine
	t.Setenv("TAKT_PROBE_NO_CACHE", "1")
	h := readWSLHost()
	t.Logf("wslHost: %+v", h)
	missing, fix := h.problem()
	t.Logf("missing: %q", missing)
	t.Logf("fix: %q", fix)
	hc := probeLinuxVMHost(true)
	if hc == nil || hc.Missing != missing || hc.Fix != fix {
		t.Errorf("probe: %+v", hc)
	}
	t.Logf("available: %v", linuxVMAvailable())
	mem, cores, note := linuxVMSize()
	t.Logf("size: %d MB, %d cores (%s)", mem, cores, note)
	if mem <= 0 || cores <= 0 {
		t.Errorf("size %d MB %d cores", mem, cores)
	}
	switch want := os.Getenv("TAKT_WSL_LIVE_EXPECT"); {
	case want == "none" && missing != "":
		t.Errorf("expected WSL 2 to work: %s", missing)
	case want != "" && want != "none" && !strings.Contains(missing, want):
		t.Errorf("expected %q missing, got %q", want, missing)
	}
	if missing != "" {
		// A job sent here anyway fails as Takt's problem, with the fix.
		var out bytes.Buffer
		err := ensureWSLDistro(context.Background(), &out, false)
		t.Logf("ensure: %v", err)
		if err == nil || !strings.Contains(err.Error(), fix) {
			t.Errorf("ensure without WSL 2: %v", err)
		}
	}
	stopIdleLinuxVM()  // nothing to stop: no distro, no jobs
	stopWSLJob("none") // no marker: touches nothing
}
