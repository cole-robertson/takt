//go:build !windows

package sysinstall

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"takt.now/takt/internal/paths"
)

// Jobs that run in the person's per-user install when it moves (a --here
// dev server, a test suite) have their runtime directories in the person's
// home, which the system's worker can't follow. The installer finds them,
// lets them finish (the caller waits), and then stops them to run again or
// leaves them running outside Takt, and records which (MovedJob, in the
// system state) so the coordinator requeues or marks each explicitly.

// PersonJob is a job attempt running in a person's per-user install.
type PersonJob struct {
	JobID   string
	Attempt int
	Key     string // its runtime directory's name: <job>-r<attempt>
	Dir     string
	PID     int // its runner's
}

// personRuntimeDir is where the person's per-user worker kept its running
// jobs (worker.JobRuntimeDir under their default cache directory).
func personRuntimeDir(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Caches", "takt", "jobs")
	}
	return filepath.Join(home, ".cache", "takt", "jobs")
}

// RunningPersonJobs are the job attempts still running in person's
// per-user install (none when they have none).
func RunningPersonJobs(person string) []PersonJob {
	if person == "" || person == "root" {
		return nil
	}
	home, _, _, err := LookupPerson(person)
	if err != nil {
		return nil
	}
	return runningJobsIn(personRuntimeDir(home), pidAlive)
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// runningJobsIn reads a runtime directory's jobs: those with no result yet
// whose runner still lives.
func runningJobsIn(root string, alive func(int) bool) []PersonJob {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []PersonJob
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if !e.IsDir() || exists(filepath.Join(dir, "result.json")) {
			continue
		}
		var req struct {
			JobID   string `json:"job_id"`
			Attempt int    `json:"attempt"`
		}
		raw, err := os.ReadFile(filepath.Join(dir, "req.json"))
		if err != nil || json.Unmarshal(raw, &req) != nil || req.JobID == "" {
			continue
		}
		pidRaw, _ := os.ReadFile(filepath.Join(dir, "pid"))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(pidRaw)))
		if !alive(pid) {
			continue
		}
		out = append(out, PersonJob{JobID: req.JobID, Attempt: req.Attempt, Key: e.Name(), Dir: dir, PID: pid})
	}
	return out
}

// StopPersonJobs stops person's running jobs (as root): their runner and
// job units in the person's user manager on Linux, else their runner's
// process group.
func StopPersonJobs(person string, jobs []PersonJob) {
	for _, j := range jobs {
		if runtime.GOOS == "linux" {
			stopUserUnits(person, "takt-runner-"+j.Key+".service", "takt-"+j.Key+".scope")
		}
		if j.PID > 0 {
			_ = syscall.Kill(-j.PID, syscall.SIGTERM)
			_ = syscall.Kill(j.PID, syscall.SIGTERM)
		}
	}
}

// LeftDetail is how a person stops a job left running at the move.
func LeftDetail(person string, j PersonJob) string {
	if runtime.GOOS == "linux" {
		return fmt.Sprintf("systemctl --user stop takt-runner-%s.service takt-%s.scope (as %s; runner pid %d)", j.Key, j.Key, person, j.PID)
	}
	return fmt.Sprintf("kill -TERM -%d (as %s)", j.PID, person)
}

// RecordMovedJobs writes what became of the jobs that ran during the move
// into sys's state, for the system's worker, and drops their runtime
// directories that came along with a moved cache: the system's worker must
// not follow a runner that still writes to the person's home.
func RecordMovedJobs(sys paths.System, moved []MovedJob, keys []string) error {
	if len(moved) == 0 {
		return nil
	}
	for _, k := range keys {
		if k != "" && !strings.ContainsAny(k, `/\`) {
			_ = os.RemoveAll(filepath.Join(sys.Cache, "jobs", k))
		}
	}
	path := filepath.Join(sys.State, MovedJobsFile)
	var all []MovedJob
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &all)
	}
	all = append(all, moved...)
	data, _ := json.MarshalIndent(all, "", "  ")
	if err := os.WriteFile(path, data, 0o640); err != nil {
		return err
	}
	return Own(sys, path)
}

// stopUserUnits stops units in person's user manager (Linux).
func stopUserUnits(person string, units ...string) {
	args := append([]string{"--user", "--machine=" + person + "@.host", "stop"}, units...)
	_ = exec.Command("systemctl", args...).Run()
}
