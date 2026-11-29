//go:build !windows

package worker

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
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

func isDetachedRunnerAlive(dir, jobID string, attempt int) bool {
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
