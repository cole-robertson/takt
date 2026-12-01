//go:build windows

package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/model"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

var procGetSystemTimes = kernel32.NewProc("GetSystemTimes")

// probeCPUAndLoad measures CPU use over a quarter second (Windows has no
// load average): the share of idle time GetSystemTimes counts, taken away.
func probeCPUAndLoad() (float64, float64) {
	read := func() (idle, total uint64, ok bool) {
		var i, k, u windows.Filetime
		r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
		ft := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
		return ft(i), ft(k) + ft(u), r != 0 // kernel time includes idle time
	}
	i1, t1, ok1 := read()
	time.Sleep(250 * time.Millisecond)
	i2, t2, ok2 := read()
	if !ok1 || !ok2 || t2 <= t1 {
		return 0, 0
	}
	busy := 100 * (1 - float64(i2-i1)/float64(t2-t1))
	return max(0, min(100, busy)), 0
}

func probeMemory() (totalMB, availMB int, psi float64) {
	var st memoryStatusEx
	st.Length = uint32(unsafe.Sizeof(st))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	if r != 0 {
		totalMB = int(st.TotalPhys / (1024 * 1024))
		availMB = int(st.AvailPhys / (1024 * 1024))
	}
	return totalMB, availMB, 0
}

func probeFreeDiskGB() int {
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
	return int(free / (1024 * 1024 * 1024))
}

func probeFeatures() []string {
	feats := []string{runtime.GOOS, runtime.GOARCH, "powershell"}
	bins := map[string]string{
		"git":    "git", // jobs are checked out with it (nativeWindowsRefusal)
		"docker": "docker",
		"go":     "go",
		"node":   "node",
		"ruby":   "ruby",
	}
	for name, bin := range bins {
		if _, err := exec.LookPath(bin); err == nil {
			feats = append(feats, name)
		}
	}
	if windowsVMReady() {
		// and Windows jobs in fresh VMs here, from a project's own image when
		// its takt.yml declares one (this build's way of building it)
		feats = append(feats, "windows-vm", model.WindowsSetupFeature)
	}
	return feats
}

// Exec would run a job in place (--here); a Windows worker runs the jobs
// it is sent in a fresh checkout instead (winnative_windows.go).
func Exec(_ context.Context, _ ExecRequest, out io.Writer) ExecResult {
	msg := "jobs run in place (--here) only on Linux; a Windows machine runs Windows jobs (--feature windows) in a checkout of their own"
	if out != nil {
		fmt.Fprintln(out, "takt:", msg)
	}
	return ExecResult{ExitCode: 1, InfraError: msg}
}

func hasSystemdUser() bool { return false }
