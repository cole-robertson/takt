package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// Each probe is a process of its own, so the cumulative counters rates come
// from (CPU time, disk and network bytes) are kept in a file until the next.

type probeCounters struct {
	Timestamp  int64    `json:"ts"`
	CPUUser    uint64   `json:"cpu_user"`
	CPUSys     uint64   `json:"cpu_sys"`
	CPUIdle    uint64   `json:"cpu_idle"`
	CPUTotal   uint64   `json:"cpu_total"`
	CoreTotal  []uint64 `json:"core_total,omitempty"`
	CoreIdle   []uint64 `json:"core_idle,omitempty"`
	DiskReadB  uint64   `json:"disk_read_b"`
	DiskWriteB uint64   `json:"disk_write_b"`
	NetRxB     uint64   `json:"net_rx_b"`
	NetTxB     uint64   `json:"net_tx_b"`
}

var counterMu sync.Mutex

func countersPath() string {
	return filepath.Join(paths.DefaultCacheDir(), "probe-counters.json")
}

func loadCounters() probeCounters {
	var c probeCounters
	data, err := os.ReadFile(countersPath())
	if err != nil {
		return c
	}
	_ = json.Unmarshal(data, &c)
	return c
}

func saveCounters(c probeCounters) {
	p := countersPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if data, err := json.Marshal(c); err == nil {
		tmp := p + ".tmp"
		if os.WriteFile(tmp, data, 0o600) == nil {
			_ = os.Rename(tmp, p)
		}
	}
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// counterRate is the per-second rate of a cumulative counter between two
// probes dtSec apart. A counter that went backwards (a reboot, a disk
// removed) or wasn't read before gives no rate: never a made-up figure.
func counterRate(cur, prev uint64, dtSec float64) (int64, bool) {
	if prev == 0 || cur < prev || dtSec <= 0 {
		return 0, false
	}
	return int64(float64(cur-prev) / dtSec), true
}

// diskRates fills in the disk read and write rates from cur and prev.
func diskRates(t *model.MachineTelemetry, cur, prev probeCounters, validDelta bool, dtSec float64) {
	if !validDelta {
		return
	}
	r, okR := counterRate(cur.DiskReadB, prev.DiskReadB, dtSec)
	w, okW := counterRate(cur.DiskWriteB, prev.DiskWriteB, dtSec)
	if okR && okW {
		t.DiskReadBPS, t.DiskWriteBPS, t.DiskIOKnown = r, w, true
	}
}

// netRates fills in the network receive and send rates from cur and prev.
func netRates(t *model.MachineTelemetry, cur, prev probeCounters, validDelta bool, dtSec float64) {
	if !validDelta {
		return
	}
	rx, okR := counterRate(cur.NetRxB, prev.NetRxB, dtSec)
	tx, okT := counterRate(cur.NetTxB, prev.NetTxB, dtSec)
	if okR && okT {
		t.NetRxBPS, t.NetTxBPS, t.NetKnown = rx, tx, true
	}
}
