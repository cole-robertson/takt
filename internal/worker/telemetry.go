package worker

import (
	"sync"

	"takt.now/takt/internal/model"
)

// probeCounters are the cumulative counters rates come from: CPU time,
// disk and network bytes.
type probeCounters struct {
	Timestamp  int64
	CPUUser    uint64
	CPUSys     uint64
	CPUIdle    uint64
	CPUTotal   uint64
	CoreTotal  []uint64
	CoreIdle   []uint64
	DiskReadB  uint64
	DiskWriteB uint64
	NetRxB     uint64
	NetTxB     uint64
}

// lastCounters are the previous probe's counters: rates are the difference
// over the time between the two.
var (
	counterMu    sync.Mutex
	lastCounters probeCounters
)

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
