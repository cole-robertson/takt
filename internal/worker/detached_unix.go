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
			jobID, att, ok := splitAttemptKey(strings.TrimSuffix(strings.TrimPrefix(name, "takt-"), ".scope"))
			if !ok || seen[jobID] {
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
		unit := "takt-runner-" + AttemptKey(jobID, attempt) + ".service"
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
