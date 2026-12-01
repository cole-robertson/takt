//go:build windows

package worker

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/model"
)

// probeTelemetry measures a Windows machine the way telemetry_unix.go does
// Linux: CPU time, disk and network bytes as rates since the previous
// probe, memory with the commit charge as its pressure. Windows has no load
// average, so none is claimed.
func probeTelemetry(memTotalMB, memAvailMB int, gpus []model.GPU) *model.MachineTelemetry {
	t := &model.MachineTelemetry{}
	now := time.Now().UnixMilli()

	counterMu.Lock()
	prev := loadCounters()
	cur := probeCounters{Timestamp: now}
	dtSec := float64(now-prev.Timestamp) / 1000.0
	validDelta := prev.Timestamp > 0 && dtSec >= 0.2 && dtSec <= 60.0

	if idle, kernel, user, ok := systemTimes(); ok {
		cur.CPUUser, cur.CPUSys, cur.CPUIdle = user, kernel-idle, idle // kernel time includes idle time
		cur.CPUTotal = kernel + user
		if validDelta && cur.CPUTotal > prev.CPUTotal && cur.CPUUser >= prev.CPUUser && cur.CPUSys >= prev.CPUSys {
			dt := float64(cur.CPUTotal - prev.CPUTotal)
			t.CPUUserPct = clampPct(float64(cur.CPUUser-prev.CPUUser) / dt * 100)
			t.CPUSysPct = clampPct(float64(cur.CPUSys-prev.CPUSys) / dt * 100)
		}
	}
	perf := readPerf()
	r, okR := perf.total(pdhDiskRead)
	w, okW := perf.total(pdhDiskWrite)
	if okR && okW {
		cur.DiskReadB, cur.DiskWriteB = r, w
		diskRates(t, cur, prev, validDelta, dtSec)
	}
	if rx, tx, ok := windowsNetBytes(interfaceTable()); ok {
		cur.NetRxB, cur.NetTxB = rx, tx
		netRates(t, cur, prev, validDelta, dtSec)
	}
	saveCounters(cur)
	counterMu.Unlock()

	t.UptimeSec = int64(windows.DurationSinceBoot().Seconds())
	if memTotalMB > 0 {
		t.MemAppsMB = max(0, memTotalMB-memAvailMB)
		t.MemFreeMB = memAvailMB
	}
	var st memoryStatusEx
	st.Length = uint32(unsafe.Sizeof(st))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st))); r != 0 {
		// TotalPageFile and AvailPageFile are the commit limit and what is
		// left of it, despite their names.
		t.MemPressure, t.MemPressureNote = windowsPressure(st.TotalPageFile-st.AvailPageFile, st.TotalPageFile)
	}
	t.DiskTotalGB = totalDiskGB()
	return t
}

// systemTimes is GetSystemTimes: idle, kernel (with idle) and user time
// since boot, in 100 ns.
func systemTimes() (idle, kernel, user uint64, ok bool) {
	var i, k, u windows.Filetime
	r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	ft := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return ft(i), ft(k), ft(u), r != 0
}

// interfaceTable lists every network interface with its byte counts.
func interfaceTable() []winIface {
	var table *windows.MibIfTable2
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormal, &table); err != nil || table == nil {
		return nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	rows := unsafe.Slice(&table.Table[0], table.NumEntries)
	out := make([]winIface, 0, len(rows))
	for _, r := range rows {
		out = append(out, winIface{Type: r.Type, Flags: r.InterfaceAndOperStatusFlags, In: r.InOctets, Out: r.OutOctets})
	}
	return out
}

func totalDiskGB() int {
	home, err := os.UserHomeDir()
	if err != nil {
		home = `C:\`
	}
	p, err := windows.UTF16PtrFromString(home)
	if err != nil {
		return 0
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return 0
	}
	return int(total >> 30)
}
