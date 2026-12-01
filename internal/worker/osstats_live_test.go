package worker

import (
	"encoding/json"
	"os"
	"runtime"
	"testing"
	"time"
)

// TestLiveOSStats probes the machine it runs on twice, three seconds
// apart, and logs what its dashboard strip would show: run it on a Mac or a
// Windows machine to see the real figures (it only reads). It keeps its
// caches in a temporary directory, never the worker's.
//
//	TAKT_LIVE_OSSTATS=1 go test ./internal/worker -run TestLiveOSStats -v
func TestLiveOSStats(t *testing.T) {
	if os.Getenv("TAKT_LIVE_OSSTATS") != "1" {
		t.Skip("set TAKT_LIVE_OSSTATS=1 to probe this machine")
	}
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)   // Windows
	t.Setenv("XDG_CACHE_HOME", tmp) // Linux
	t.Setenv("HOME", tmp)           // macOS caches
	t.Setenv("TAKT_STATE_DIR", tmp)
	start := time.Now()
	_ = ProbeWith("live", "", true)
	first := time.Since(start)
	time.Sleep(3 * time.Second)
	start = time.Now()
	m := ProbeWith("live", "", false) // as a heartbeat does: power read once above
	second := time.Since(start)
	tel := *m.Telemetry
	tel.TopCPU, tel.TopMem = nil, nil
	out, _ := json.MarshalIndent(map[string]any{
		"os": runtime.GOOS, "probe_ms": []int64{first.Milliseconds(), second.Milliseconds()},
		"cpu_use_pct": m.CPUUsePct, "mem_total_mb": m.MemTotalMB, "mem_avail_mb": m.MemAvailMB,
		"telemetry": tel, "gpus": m.GPUs, "power": m.Power,
	}, "", "  ")
	t.Logf("%s", out)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if !tel.DiskIOKnown || !tel.NetKnown || tel.MemPressure == "" {
			t.Errorf("disk %v, network %v, pressure %q", tel.DiskIOKnown, tel.NetKnown, tel.MemPressure)
		}
		for _, g := range m.GPUs {
			if !g.UtilKnown {
				t.Errorf("no load for %s", g.Model)
			}
		}
	}
}
