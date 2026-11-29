//go:build windows

package worker

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const (
	createNewProcessGroup = 0x00000200
	detachedProcess       = 0x00000008
)

func workerExecutable() (string, error) {
	if p := os.Getenv("TAKT_WORKER_BIN"); p != "" {
		return p, nil
	}
	return os.Executable()
}

func spawnDetachedRunner(dir, jobID string, attempt int, sealedSecrets string) error {
	exe, err := workerExecutable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "worker", "run-detached", dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNewProcessGroup | detachedProcess,
	}
	if sealedSecrets != "" {
		cmd.Env = append(os.Environ(), "TAKT_SEALED_SECRETS="+sealedSecrets)
	}
	if err := cmd.Start(); err != nil {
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
	pid := readPIDFile(dir)
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	return err == nil && p != nil
}

// detachProcess starts cmd detached from the SSH session's console.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | detachedProcess}
}
