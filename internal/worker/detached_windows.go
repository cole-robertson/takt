//go:build windows

package worker

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// A detached runner has a console of its own with no window (never
// DETACHED_PROCESS: the cmd.exe it starts would open a console window on
// the desktop of whoever uses the machine), and leaves the worker's Job
// Object when it may, so it outlives a worker restart.
const (
	createNewProcessGroup  = 0x00000200
	createNoWindow         = 0x08000000
	createBreakawayFromJob = 0x01000000
)

func workerExecutable() (string, error) {
	if p := os.Getenv("TAKT_WORKER_BIN"); p != "" {
		return p, nil
	}
	return os.Executable()
}

func spawnDetachedRunner(exe, dir, jobID string, attempt int, sealedSecrets string) error {
	start := func(flags uint32) (*exec.Cmd, error) {
		cmd := exec.Command(exe, "worker", "run-detached", dir)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		if sealedSecrets != "" {
			cmd.Env = append(os.Environ(), "TAKT_SEALED_SECRETS="+sealedSecrets)
		}
		return cmd, cmd.Start()
	}
	cmd, err := start(createNewProcessGroup | createNoWindow | createBreakawayFromJob)
	if err != nil {
		// The worker's Job Object doesn't allow leaving it.
		cmd, err = start(createNewProcessGroup | createNoWindow)
	}
	if err != nil {
		return fmt.Errorf("start detached runner: %w", err)
	}
	_ = os.WriteFile(dir+"\\pid", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	_ = cmd.Process.Release()
	return nil
}

func IsJobScopeActive(_ string, _ int) bool { return false }

func ActiveLocalJobScopes() []struct {
	JobID   string
	Attempt int
} {
	return nil
}

func isDetachedRunnerAlive(dir, _ string, _ int) bool {
	return takt(readPIDFile(dir))
}

// detachProcess starts cmd in a process group of its own, with no window.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | createNoWindow}
}
