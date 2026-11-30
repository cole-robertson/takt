package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/gitship"
)

// A Windows job's own worker (ephemeral.go) runs the job natively: its
// checkout of the snapshot, the command run by cmd.exe exactly as given
// (`cmd /c` semantics), its output streamed, and its memory capped by a
// Job Object, which also holds every process the command starts, so a
// timeout or a cancel ends them all.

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
	runStart := time.Now()
	res := runCapped(ctx, winCommandLine(req.Command), dir, req.Env, req.MemMB, out)
	res.PrepareSec, res.RunSec = prepSec, time.Since(runStart).Seconds()
	return res
}

// runCapped runs cmdline under cmd.exe in dir, in a Job Object capped at
// memMB.
func runCapped(ctx context.Context, cmdline, dir string, env []string, memMB int, out io.Writer) ExecResult {
	job, err := windows.CreateJobObject(nil, nil)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + cmdline + `"`}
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
	if h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
		_ = windows.AssignProcessToJobObject(job, h)
		windows.CloseHandle(h)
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
