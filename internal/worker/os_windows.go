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

func probeCPUAndLoad() (float64, float64) { return 0, 0 }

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
	return feats
}

// Exec would run a job in place; Windows workers run jobs only in containers.
func Exec(_ context.Context, _ ExecRequest, out io.Writer) ExecResult {
	msg := "jobs run in place (--here) only on Linux; Windows workers run jobs in containers"
	if out != nil {
		fmt.Fprintln(out, "takt:", msg)
	}
	return ExecResult{ExitCode: 1, InfraError: msg}
}

func Freeze(_ string) error { return fmt.Errorf("freeze not supported on windows") }
func Thaw(_ string) error   { return nil }
func Stop(_ string) error   { return nil }

// StopAttempt is a no-op on Windows, which runs no jobs of its own yet.
func StopAttempt(_ string, _ int) error { return nil }

// ReapResult lists what Reap stopped.
type ReapResult struct {
	Reaped []string `json:"reaped"`
}

// ReapContainers, when set, removes Takt job containers whose job is not in keep.
var ReapContainers func(keep map[string]bool)

// Reap finds no detached job trees on Windows yet.
func Reap(_ map[string]bool, _ time.Duration) ReapResult { return ReapResult{} }

func hasSystemdUser() bool { return false }
