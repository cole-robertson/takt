//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func workerExecutable() (string, error) {
	if p := os.Getenv("TAKT_WORKER_BIN"); p != "" {
		return p, nil
	}
	return os.Executable()
}

func spawnDetachedRunner(exe, dir, jobID string, attempt int, sealedSecrets string) error {
	b := background{
		unit:        "takt-runner-" + AttemptKey(jobID, attempt),
		slice:       "takt.slice",
		description: "Takt detached runner " + jobID,
	}
	if sealedSecrets != "" {
		b.env = []string{"TAKT_SEALED_SECRETS=" + sealedSecrets}
	}
	pid, err := startBackground(b, exe, "worker", "run-detached", dir)
	if pid > 0 {
		// Without systemd the runner is found by its pid.
		_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(pid)), 0o600)
	}
	return err
}

// IsJobScopeActive reports whether the systemd scope for (jobID, attempt) is currently active with processes.
func IsJobScopeActive(jobID string, attempt int) bool {
	if !hasSystemdUser() {
		return false
	}
	unit := "takt-" + AttemptKey(jobID, attempt)
	if data, err := os.ReadFile(filepath.Join(cgroupPath(unit), "cgroup.procs")); err == nil && strings.TrimSpace(string(data)) != "" {
		return true
	}
	return exec.Command("systemctl", "--user", "is-active", "--quiet", unit+".scope").Run() == nil
}

func isDetachedRunnerAlive(dir, jobID string, attempt int) bool {
	if IsJobScopeActive(jobID, attempt) {
		return true
	}
	if hasSystemdUser() {
		unit := "takt-runner-" + AttemptKey(jobID, attempt) + ".service"
		if err := exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run(); err == nil {
			return true
		}
	}
	pid := readPIDFile(dir)
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM // another user's process still runs
}

// spawnPush starts `takt worker push-image <req>` outside the job's runner,
// logging to dir/push.log without systemd.
func spawnPush(exe, req, dir string) error {
	_, err := startBackground(background{
		unit:        "takt-push-" + strings.TrimSuffix(strings.TrimPrefix(filepath.Base(req), "push-"), ".json"),
		slice:       "takt.slice",
		description: "Takt image push",
		maxSec:      1860,
		log:         filepath.Join(dir, "push.log"),
	}, exe, "worker", "push-image", req)
	return err
}
