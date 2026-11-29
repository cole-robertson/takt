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

// Exec runs a command inside a Windows Job Object with memory limits and kill-on-close.
func Exec(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if req.TimeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSec)*time.Second)
		defer cancel()
	}

	jobHandle, err := windows.CreateJobObject(nil, nil)
	if err == nil {
		defer windows.CloseHandle(jobHandle)
		var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if req.MemMB > 0 {
			limit.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
			limit.JobMemoryLimit = uintptr(req.MemMB) * 1024 * 1024
		}
		_, _ = windows.SetInformationJobObject(
			jobHandle,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&limit)),
			uint32(unsafe.Sizeof(limit)),
		)
	}

	cmd := exec.CommandContext(ctx, "cmd.exe", "/C", req.Command)
	if req.WorkDir != "" {
		st, err := os.Stat(req.WorkDir)
		if err != nil || !st.IsDir() {
			msg := fmt.Sprintf("working directory does not exist: %s", req.WorkDir)
			if out != nil {
				fmt.Fprintln(out, "takt worker:", msg)
			}
			return ExecResult{ExitCode: 2, InfraError: msg}
		}
		cmd.Dir = req.WorkDir
	}
	cmd.Env = append(os.Environ(), req.Env...)
	cmd.Stdout = out
	cmd.Stderr = out

	if err := cmd.Start(); err != nil {
		return ExecResult{ExitCode: 1, InfraError: err.Error()}
	}
	if jobHandle != 0 {
		if hProc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			_ = windows.AssignProcessToJobObject(jobHandle, hProc)
			_ = windows.CloseHandle(hProc)
		}
	}

	err = cmd.Wait()
	res := ExecResult{}
	if jobHandle != 0 {
		var ext windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		if err := windows.QueryInformationJobObject(
			jobHandle,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&ext)),
			uint32(unsafe.Sizeof(ext)),
			nil,
		); err == nil {
			res.PeakMemMB = int(ext.PeakJobMemoryUsed / (1024 * 1024))
		}
	}
	if err == nil {
		return res
	}
	if ctx.Err() == context.DeadlineExceeded {
		res.ExitCode = 124
		res.InfraError = "timeout"
		return res
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		res.ExitCode = exitErr.ExitCode()
		return res
	}
	res.ExitCode = 1
	res.InfraError = err.Error()
	return res
}

func Freeze(_ string) error { return fmt.Errorf("freeze not supported on windows") }
func Thaw(_ string) error   { return nil }
func Stop(_ string) error   { return nil }

// StopAttempt is a no-op on Windows (jobs run in the SSH session's job object).
func StopAttempt(_ string, _ int) error { return nil }

// ReapResult lists what Reap stopped.
type ReapResult struct {
	Reaped []string `json:"reaped"`
}

// ReapContainers, when set, removes Takt job containers whose job is not in keep.
var ReapContainers func(keep map[string]bool)

// Reap finds no detached job trees on Windows yet.
func Reap(_ map[string]bool, _ time.Duration) ReapResult { return ReapResult{} }
