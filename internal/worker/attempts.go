package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// A job attempt's runtime directory (JobRuntimeDir) is how every OS's
// worker finds, owns and reaps its attempts; stopping them is the OS's own
// (stop_unix.go, winjobs_windows.go).

func jobRuntimeDirs(clean string, attempt int) []string {
	base := filepath.Dir(JobRuntimeDir(clean, 0))
	if attempt >= 0 {
		return []string{filepath.Join(base, fmt.Sprintf("%s-r%d", clean, attempt))}
	}
	matches, _ := filepath.Glob(filepath.Join(base, clean+"-r*"))
	var out []string
	for _, m := range matches {
		if _, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(m), clean+"-r")); err == nil {
			out = append(out, m)
		}
	}
	return out
}

// coordinatorJobID matches the ids the coordinator gives jobs
// (20261129-022028-83022ff1). Anything else, such as the local-<time> jobs
// `takt run` starts when the coordinator is down, is never reaped.
var coordinatorJobID = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)

// ReapResult lists what Reap stopped, as "<job>-r<attempt>" keys.
type ReapResult struct {
	Reaped []string `json:"reaped"`
}

// ReapContainers, when set, removes the Takt job containers (and sidecar
// projects) whose sanitized job id reapable accepts. The container runner
// sets it; Reap calls it on every pass.
var ReapContainers func(reapable func(job string) bool)

// OwnsJob reports whether the coordinator named owner started an attempt of
// job on this machine: an attempt's runtime directory here holds its
// req.json, naming owner, or naming no owner (started by a build from before
// owners were recorded, or by a coordinator that names none). Units,
// containers and VMs are seen by every Takt on the machine; the runtime
// directory is the worker's own, under its HOME.
func OwnsJob(job, owner string) bool {
	for _, base := range runtimeBases() {
		dirs, _ := filepath.Glob(filepath.Join(base, sanitizeUnit(job)+"-r*"))
		for _, dir := range dirs {
			if _, _, ok := splitAttemptKey(filepath.Base(dir)); !ok {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, "req.json"))
			if err != nil {
				continue
			}
			var req struct {
				Owner string `json:"owner"`
			}
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			if req.Owner == "" || owner == "" || req.Owner == owner {
				return true
			}
		}
	}
	return false
}

// runtimeBases are the directories holding attempts' runtime directories
// (JobRuntimeDir), the current one first.
func runtimeBases() []string {
	cur := filepath.Join(paths.DefaultCacheDir(), "jobs")
	bases := []string{cur}
	if home, err := os.UserHomeDir(); err == nil {
		if old := filepath.Join(home, ".cache", "takt", "jobs"); old != cur {
			bases = append(bases, old)
		}
	}
	return bases
}

// splitAttemptKey parses "<job>-r<attempt>", dropping the -prep and -mise
// suffixes of the setup scopes so they count as their job's attempt.
func splitAttemptKey(key string) (job string, attempt int, ok bool) {
	idx := strings.LastIndex(key, "-r")
	if idx <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(key[idx+2:])
	if err != nil || n < 0 {
		return "", 0, false
	}
	job = strings.TrimSuffix(strings.TrimSuffix(key[:idx], "-prep"), "-mise")
	return job, n, job != ""
}

// attemptStartedWithin says whether an attempt's runtime directory was set
// up less than grace ago: a VM starting for a job the coordinator placed
// after it made its keep list.
func attemptStartedWithin(job string, attempt int, grace time.Duration, now time.Time) bool {
	fi, err := os.Stat(filepath.Join(JobRuntimeDir(job, attempt), "req.json"))
	return err == nil && now.Sub(fi.ModTime()) < grace
}
