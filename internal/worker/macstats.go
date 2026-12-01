package worker

import (
	"fmt"
	"regexp"
	"strconv"
)

// What a Mac's probe reads without root and without installing anything:
// IOKit's registry through ioreg for disk bytes and GPU load, and the
// kernel's memory pressure level through sysctl.

// ioregDiskArgs lists every block storage driver's cumulative statistics
// (a few hundred bytes, about 20 ms).
var ioregDiskArgs = []string{"-r", "-c", "IOBlockStorageDriver", "-d", "1", "-k", "Statistics"}

// ioregGPUArgs lists the GPU's accelerator with its PerformanceStatistics.
var ioregGPUArgs = []string{"-r", "-c", "IOAccelerator", "-d", "1"}

var ioregBytes = regexp.MustCompile(`"Bytes \((Read|Write)\)"=(\d+)`)

// parseIORegBlockStorage sums the bytes every disk has read and written
// since boot, from `ioreg -r -c IOBlockStorageDriver -d 1 -k Statistics`.
func parseIORegBlockStorage(out string) (read, write uint64, ok bool) {
	for _, m := range ioregBytes.FindAllStringSubmatch(out, -1) {
		n, err := strconv.ParseUint(m[2], 10, 64)
		if err != nil {
			continue
		}
		if m[1] == "Read" {
			read += n
		} else {
			write += n
		}
		ok = true
	}
	return read, write, ok
}

var (
	ioregDeviceUtil = regexp.MustCompile(`"Device Utilization %"=(\d+)`)
	ioregGPUMemory  = regexp.MustCompile(`"In use system memory"=(\d+)`)
)

// parseIORegAccelerator reads the GPU's load ("Device Utilization %", what
// Activity Monitor's GPU History shows) and the memory it has in use, from
// `ioreg -r -c IOAccelerator -d 1`. With several accelerators it is the
// busiest one's load and all their memory.
func parseIORegAccelerator(out string) (utilPct, memUsedMB int, ok bool) {
	for _, m := range ioregDeviceUtil.FindAllStringSubmatch(out, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			utilPct, ok = max(utilPct, min(n, 100)), true
		}
	}
	var mem uint64
	for _, m := range ioregGPUMemory.FindAllStringSubmatch(out, -1) {
		if n, err := strconv.ParseUint(m[1], 10, 64); err == nil {
			mem += n
		}
	}
	return utilPct, int(mem >> 20), ok
}

// darwinPressure names macOS's memory pressure level
// (kern.memorystatus_vm_pressure_level: 1 normal, 2 warning, 4 critical,
// Activity Monitor's green, yellow and red), with the share of memory the
// kernel counts as free (kern.memorystatus_level) when known.
func darwinPressure(level, freePct int) (name, note string) {
	switch level {
	case 1:
		name = "normal"
	case 2:
		name = "warn"
	case 4:
		name = "critical"
	default:
		return "", ""
	}
	note = "macOS memory pressure"
	if freePct > 0 && freePct <= 100 {
		note += fmt.Sprintf(", %d%% of memory free", freePct)
	}
	return name, note
}
