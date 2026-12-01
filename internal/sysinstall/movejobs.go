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
	"time"

	"takt.now/takt/internal/paths"
)

// Jobs that run in the person's per-user install when it moves (a --here
// dev server, a test suite) have their runtime directories in the person's
// home, which the system's worker can't follow. The installer finds them,
// lets them finish (the caller waits), and then stops them to run again or
// leaves them running outside Takt, and records which (MovedJob, in the
// system state) so the coordinator requeues or marks each explicitly.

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
	_, uid, _, _ := LookupPerson(person)
	for _, j := range jobs {
		if runtime.GOOS == "linux" {
			stopUserUnits(person, "takt-runner-"+j.Key+".service", "takt-"+j.Key+".scope")
			// Whatever its units' stop left (a manager that couldn't be
			// asked): every process in the job's cgroups, by the kernel.
			for _, cg := range jobCgroups(uid, j.Key) {
				killCgroup(cg)
			}
		}
		if j.PID > 0 {
			_ = syscall.Kill(-j.PID, syscall.SIGTERM)
			_ = syscall.Kill(j.PID, syscall.SIGTERM)
		}
	}
	for i := 0; i < 50; i++ { // its processes end, and free what they held (a port)
		if len(runningJobsIn(personJobsRoot(jobs), pidAlive)) == 0 && !cgroupsBusy(uid, jobs) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func personJobsRoot(jobs []PersonJob) string {
	if len(jobs) == 0 {
		return ""
	}
	return filepath.Dir(jobs[0].Dir)
}

// jobCgroups are the cgroups of job key's runner and scope in the user
// manager of uid.
func jobCgroups(uid int, key string) []string {
	base := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service", uid, uid)
	var out []string
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if n := d.Name(); n == "takt-"+key+".scope" || n == "takt-runner-"+key+".service" {
			out = append(out, p)
			return filepath.SkipDir
		}
		return nil
	})
	return out
}

// killCgroup kills every process in a cgroup (cgroup.kill, else each).
func killCgroup(dir string) {
	if os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0o644) == nil {
		return
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	for _, f := range strings.Fields(string(raw)) {
		if pid, err := strconv.Atoi(f); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func cgroupsBusy(uid int, jobs []PersonJob) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	for _, j := range jobs {
		for _, cg := range jobCgroups(uid, j.Key) {
			if raw, err := os.ReadFile(filepath.Join(cg, "cgroup.procs")); err == nil && strings.TrimSpace(string(raw)) != "" {
				return true
			}
		}
	}
	return false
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
