package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/gitship"
)

// A Windows worker runs a job natively, whether it is a Windows machine
// that joined the fleet or a Windows job's own worker in its VM
// (ephemeral.go): its checkout of the snapshot, the command run by cmd.exe
// exactly as given (`cmd /c` semantics), its output streamed, and its
// memory capped by a Job Object named after the attempt, which also holds
// every process the command starts, so a timeout or a cancel (Stop) ends
// them all. The machine stays awake while it runs.

func runNativeWindowsJob(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	start := time.Now()
	repoRoot, _, err := gitship.WorkerClone("", req.RepoID, req.RemoteGitURL, req.SnapshotRef, req.JobID)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "git checkout: " + err.Error()}
	}
	if err := gitship.SetBase("", req.RepoID, req.RemoteGitURL, req.BaseRef, req.BaseBranch, repoRoot); err != nil {
		fmt.Fprintf(out, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
	}
	dir := repoRoot
	if sub := filepath.Clean(req.WorkSubdir); req.WorkSubdir != "" && !filepath.IsAbs(sub) && !strings.HasPrefix(sub, "..") {
		dir = filepath.Join(repoRoot, sub)
	}
	prepSec := time.Since(start).Seconds()
	fmt.Fprintf(out, "takt: running on Windows (%s)\n", formatMemCap(req.MemMB))
	defer keepSystemAwake()()
	runStart := time.Now()
	if req.PrepareCmd != "" {
		// Prepare runs first, as cmd.exe runs it; the job runs only if it passes.
		fmt.Fprintf(out, "takt: preparing: %s\n", req.PrepareCmd)
		pres := runCapped(ctx, jobObjectName(req.JobID, req.Attempt)+"-prepare", winCommandLine(req.PrepareCmd), dir, req.Env, req.MemMB, out)
		if pres.ExitCode != 0 || pres.InfraError != "" {
			if pres.InfraError == "" && pres.FailReason == "" {
				fmt.Fprintln(out, prepareFailedLine(pres.ExitCode))
			}
			pres.PrepareSec, pres.RunSec = prepSec, time.Since(runStart).Seconds()
			return pres
		}
	}
	res := runCapped(ctx, jobObjectName(req.JobID, req.Attempt), winCommandLine(req.Command), dir, req.Env, req.MemMB, out)
	res.PrepareSec, res.RunSec = prepSec, time.Since(runStart).Seconds()
	return res
}

// runCapped runs cmdline under cmd.exe in dir, in a Job Object called name
// and capped at memMB.
func runCapped(ctx context.Context, name, cmdline, dir string, env []string, memMB int, out io.Writer) ExecResult {
	jobName, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "job object: " + err.Error()}
	}
	job, err := windows.CreateJobObject(nil, jobName)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "job object: " + err.Error()}
	}
	defer windows.CloseHandle(job)
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if memMB > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(memMB) << 20
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return ExecResult{ExitCode: 1, InfraError: "job object limits: " + err.Error()}
	}

	cmd := exec.Command("cmd.exe")
	// Started suspended, so nothing it starts runs before it is in the Job
	// Object, and with no console window: the worker runs hidden.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + cmdline + `"`,
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW}
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || strings.EqualFold(k, "PATH") || strings.EqualFold(k, "HOME") {
			continue // the host's Linux paths would break Windows' own
		}
		cmd.Env = append(cmd.Env, kv)
	}
	w := &lockedWriter{w: out}
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		return ExecResult{ExitCode: 1, InfraError: "start: " + err.Error()}
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, h)
		windows.CloseHandle(h)
	}
	if err == nil {
		err = resumeProcess(cmd.Process.Pid)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return ExecResult{ExitCode: 1, InfraError: "job object: " + err.Error()}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		_ = windows.TerminateJobObject(job, 1)
		<-done
		return ExecResult{ExitCode: 124, InfraError: "timeout"}
	}
	res := ExecResult{}
	var q windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&q)), uint32(unsafe.Sizeof(q)), nil) == nil {
		res.PeakMemMB = int(q.PeakJobMemoryUsed >> 20)
	}
	if ee, ok := waitErr.(*exec.ExitError); ok {
		res.ExitCode = ee.ExitCode()
	} else if waitErr != nil {
		res.ExitCode, res.InfraError = 1, waitErr.Error()
	}
	if memMB > 0 && res.ExitCode != 0 && res.PeakMemMB >= memMB-16 {
		res.FailReason = fmt.Sprintf("killed: memory cap %s reached", formatMemCap(memMB))
	}
	return res
}

var procSetThreadExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

// keepSystemAwake keeps Windows from sleeping while a job runs, as a
// power request on a thread of its own (ES_SYSTEM_REQUIRED; never the
// display), and returns the func that lets it sleep again. It changes no
// power setting.
func keepSystemAwake() func() {
	const esContinuous, esSystemRequired = 0x80000000, 0x00000001
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread() // the request belongs to the thread that made it
		defer runtime.UnlockOSThread()
		procSetThreadExecutionState.Call(esContinuous | esSystemRequired)
		<-done
		procSetThreadExecutionState.Call(esContinuous)
	}()
	return func() { close(done) }
}
