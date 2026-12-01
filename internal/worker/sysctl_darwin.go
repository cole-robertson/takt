//go:build darwin

package worker

import (
	"encoding/binary"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Reading sysctls directly saves a fork and exec of sysctl(8) each, which
// cost 20 to 60 ms apiece on a Mac mini under load.

func sysctlLoadAvg() (l1, l5, l15 float64, ok bool) {
	raw, err := unix.SysctlRaw("vm.loadavg")
	// struct loadavg { fixpt_t ldavg[3]; long fscale; } with fscale 8-byte aligned.
	if err != nil || len(raw) < 24 {
		return 0, 0, 0, false
	}
	scale := float64(binary.LittleEndian.Uint64(raw[16:24]))
	if scale <= 0 {
		return 0, 0, 0, false
	}
	l1 = float64(binary.LittleEndian.Uint32(raw[0:4])) / scale
	l5 = float64(binary.LittleEndian.Uint32(raw[4:8])) / scale
	l15 = float64(binary.LittleEndian.Uint32(raw[8:12])) / scale
	return l1, l5, l15, true
}

func sysctlBootTime() (time.Time, bool) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil || tv.Sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(tv.Sec, int64(tv.Usec)*1000), true
}

func sysctlMemSize() (int64, bool) {
	v, err := unix.SysctlUint64("hw.memsize")
	if err != nil || v == 0 {
		return 0, false
	}
	return int64(v), true
}

// sysctlSwapMB reads struct xsw_usage { u_int64_t total, avail, used; ... }.
func sysctlSwapMB() (totalMB, usedMB int, ok bool) {
	raw, err := unix.SysctlRaw("vm.swapusage")
	if err != nil || len(raw) < 24 {
		return 0, 0, false
	}
	total := binary.LittleEndian.Uint64(raw[0:8])
	used := binary.LittleEndian.Uint64(raw[16:24])
	return int(total / (1024 * 1024)), int(used / (1024 * 1024)), true
}

// sysctlMemPressure reads macOS's memory pressure level (1, 2 or 4) and
// the share of memory the kernel counts as free.
func sysctlMemPressure() (level, freePct int, ok bool) {
	l, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return 0, 0, false
	}
	f, _ := unix.SysctlUint32("kern.memorystatus_level")
	return int(l), int(f), true
}

// appleChip names an Apple Silicon Mac's chip ("Apple M4"); "" on Intel.
func appleChip() string {
	s, err := unix.Sysctl("machdep.cpu.brand_string")
	if err != nil || !strings.HasPrefix(s, "Apple") {
		return ""
	}
	return strings.TrimSpace(s)
}
