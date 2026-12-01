package worker

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// systemProcs lists the Mac's processes from the kernel (no ps to start
// every half second).
func systemProcs() ([]procEntry, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	out := make([]procEntry, 0, len(kps))
	for _, k := range kps {
		out = append(out, procEntry{pid: int(k.Proc.P_pid), ppid: int(k.Eproc.Ppid), pgid: int(k.Eproc.Pgid)})
	}
	return out, nil
}

// systemProcsMemKB is each process's physical footprint, the memory macOS
// charges it (Activity Monitor's Memory: its own pages, compressed ones
// included, not the shared libraries every process maps, which its
// resident size counts again in each). A process the worker may not read
// (a --here job run as its person) falls back to its resident size.
func systemProcsMemKB(pids []int) map[int]int64 {
	out := map[int]int64{}
	var other []int
	for _, p := range pids {
		if kb, ok := physFootprintKB(p); ok {
			out[p] = kb
		} else {
			other = append(other, p)
		}
	}
	for p, kb := range psMemKB(other) {
		out[p] = kb
	}
	return out
}

// rusageInfoV0 is the start of struct rusage_info_v0 (sys/resource.h).
type rusageInfoV0 struct {
	UUID          [16]byte
	UserTime      uint64
	SystemTime    uint64
	PkgIdleWkups  uint64
	InterruptWkup uint64
	Pageins       uint64
	WiredSize     uint64
	ResidentSize  uint64
	PhysFootprint uint64
	ProcStartAbs  uint64
	ProcExitAbs   uint64
}

// physFootprintKB is proc_pid_rusage(pid, RUSAGE_INFO_V0)'s
// ri_phys_footprint, through the proc_info system call libproc wraps
// (Takt builds without cgo).
func physFootprintKB(pid int) (int64, bool) {
	const procInfoCallPIDRusage, rusageInfoV0Flavor = 9, 0
	var ri rusageInfoV0
	_, _, errno := syscall.Syscall6(unix.SYS_PROC_INFO, procInfoCallPIDRusage, uintptr(pid), rusageInfoV0Flavor, 0, uintptr(unsafe.Pointer(&ri)), 0)
	if errno != 0 {
		return 0, false
	}
	return int64(ri.PhysFootprint >> 10), true
}
