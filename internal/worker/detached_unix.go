//go:build !windows

package worker

import (
	"fmt"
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

func spawnDetachedRunner(dir, jobID string, attempt int, sealedSecrets string) error {
	exe, err := workerExecutable()
	if err != nil {
		return err
	}
	if hasSystemdUser() {
		unit := fmt.Sprintf("takt-runner-%s-r%d", sanitizeUnit(jobID), attempt)
		args := []string{
			"--user", "--quiet", "--collect",
			"--unit=" + unit,
			"--slice=takt.slice",
			"--description=Takt detached runner " + jobID,
		}
		if sealedSecrets != "" {
			args = append(args, "--setenv=TAKT_SEALED_SECRETS="+sealedSecrets)
		}
		args = append(args, "--", exe, "worker", "run-detached", dir)
		if out, err := exec.Command("systemd-run", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemd-run detached: %w (%s)", err, string(out))
		}
		return nil
	}

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devNull.Close()

	cmd := exec.Command(exe, "worker", "run-detached", dir)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if sealedSecrets != "" {
		cmd.Env = append(os.Environ(), "TAKT_SEALED_SECRETS="+sealedSecrets)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start detached runner: %w", err)
	}
	_ = os.WriteFile(dir+"/pid", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	_ = cmd.Process.Release()
	return nil
}

// IsJobScopeActive reports whether the systemd scope for (jobID, attempt) is currently active with processes.
func IsJobScopeActive(jobID string, attempt int) bool {
	if !hasSystemdUser() {
		return false
	}
	unit := fmt.Sprintf("takt-%s-r%d", sanitizeUnit(jobID), attempt)
	if data, err := os.ReadFile(filepath.Join(cgroupPath(unit), "cgroup.procs")); err == nil && strings.TrimSpace(string(data)) != "" {
		return true
	}
	return exec.Command("systemctl", "--user", "is-active", "--quiet", unit+".scope").Run() == nil
}

// ActiveLocalJobScopes returns (jobID, attempt) pairs for every active Takt job scope on this host.
func ActiveLocalJobScopes() []struct {
	JobID   string
	Attempt int
} {
	if !hasSystemdUser() {
		return nil
	}
	uid := os.Getuid()
	dirs := []string{
		fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/takt.slice/takt-jobs.slice", uid, uid),
		fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/takt-jobs.slice", uid, uid),
	}
	seen := map[string]bool{}
	var out []struct {
		JobID   string
		Attempt int
	}
	for _, base := range dirs {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || !strings.HasPrefix(name, "takt-") || !strings.HasSuffix(name, ".scope") {
				continue
			}
			procs, err := os.ReadFile(filepath.Join(base, name, "cgroup.procs"))
			if err != nil || strings.TrimSpace(string(procs)) == "" {
				continue
			}
			trimmed := strings.TrimSuffix(strings.TrimPrefix(name, "takt-"), ".scope")
			idx := strings.LastIndex(trimmed, "-r")
			if idx <= 0 {
				continue
			}
			jobID := trimmed[:idx]
			att, err := strconv.Atoi(trimmed[idx+2:])
			if err != nil || seen[jobID] {
				continue
			}
			seen[jobID] = true
			out = append(out, struct {
				JobID   string
				Attempt int
			}{JobID: jobID, Attempt: att})
		}
	}
	return out
}

func isDetachedRunnerAlive(dir, jobID string, attempt int) bool {
	if IsJobScopeActive(jobID, attempt) {
		return true
	}
	if hasSystemdUser() {
		unit := fmt.Sprintf("takt-runner-%s-r%d.service", sanitizeUnit(jobID), attempt)
		if err := exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run(); err == nil {
			return true
		}
	}
	pid := readPIDFile(dir)
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// detachProcess starts cmd in a session of its own so it outlives the SSH session.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
