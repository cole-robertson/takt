package worker

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"takt.now/takt/internal/agentscope"
	"takt.now/takt/internal/model"
)

// A job stalled at its own memory cap shows in the machine's memory
// pressure too: on cgroup v2 a task waiting for memory counts toward every
// cgroup above it, up to /proc/pressure/memory. A test suite thrashing
// in a 2 GB container made a 31 GB machine with 24 GB free read 32%, and
// Takt refused every other job there. So the machine's pressure, the one
// admission goes by, is read from the cgroups outside Takt's job slices,
// and the jobs' own is kept beside it.

// sessionsAtCap are the agent sessions under root stalled at their own
// memory cap, and their cgroup folders. A session's project is the folder
// its agent works in, read from procRoot, when the worker may read it (a
// worker running as its own account can't see another user's).
func sessionsAtCap(root, procRoot string) ([]model.SessionPressure, []string) {
	var out []model.SessionPressure
	var dirs []string
	for _, p := range agentscope.List(root) {
		if !p.AtCap() {
			continue
		}
		s := model.SessionPressure{
			Agent: p.Agent, Project: sessionProject(procRoot, p.PID), Scope: p.Scope,
			MemMB: int(p.Current >> 20), CapMB: int(p.Cap() >> 20), PSIFull: p.Full,
		}
		for _, pr := range agentscope.Top(p.Dir, procRoot, 3, map[int]bool{p.PID: true}) {
			s.Procs = append(s.Procs, model.SessionProc{PID: pr.PID, MemMB: int(pr.RSS >> 20), Command: programAndFirstArg(pr.Command)})
		}
		out = append(out, s)
		dirs = append(dirs, p.Dir)
	}
	return out, dirs
}

// programAndFirstArg is a command line's program and its first argument
// that isn't an option: "ruby bin/minitest-queue".
func programAndFirstArg(cmd string) string {
	words := strings.Fields(cmd)
	if len(words) == 0 {
		return ""
	}
	for _, w := range words[1:] {
		if !strings.HasPrefix(w, "-") && !strings.Contains(w, "=") {
			return words[0] + " " + strings.TrimSuffix(w, "...")
		}
	}
	return words[0]
}

// sessionProject names the folder pid works in: the repository it is in
// (a git worktree by its repository), else the folder itself.
func sessionProject(procRoot string, pid int) string {
	cwd, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "cwd"))
	if err != nil || !filepath.IsAbs(cwd) {
		return ""
	}
	for dir, i := cwd, 0; i < 12; dir, i = filepath.Dir(dir), i+1 {
		st, err := os.Stat(filepath.Join(dir, ".git"))
		if err == nil && st.IsDir() {
			return filepath.Base(dir)
		}
		if err == nil {
			b, _ := os.ReadFile(filepath.Join(dir, ".git"))
			if gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
				if i := strings.Index(filepath.ToSlash(gitdir), "/.git/"); i > 0 {
					return filepath.Base(gitdir[:i])
				}
			}
			return filepath.Base(dir)
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return filepath.Base(cwd)
}

// readPSI reads a PSI file's "some" line: the share of the last 10 and 60
// seconds in which some task waited (ok false when it can't be read).
func readPSI(path string) (avg10, avg60 float64, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "some ") {
			continue
		}
		for _, tok := range strings.Fields(line) {
			if v, found := strings.CutPrefix(tok, "avg10="); found {
				avg10, _ = strconv.ParseFloat(v, 64)
			} else if v, found := strings.CutPrefix(tok, "avg60="); found {
				avg60, _ = strconv.ParseFloat(v, 64)
			}
		}
		return avg10, avg60, true
	}
	return 0, 0, false
}

// runningJobCgroups are the cgroups of the jobs running here now, as their
// watches found them: a container's scope may sit outside Takt's slices
// (Docker's cgroupfs driver, or a daemon set up before them).
var runningJobCgroups sync.Map // dir → the job's id ("" when its watch doesn't know it)

func addRunningJobCgroup(dir string) { addRunningJobCgroupFor(dir, "") }

func addRunningJobCgroupFor(dir, jobID string) {
	if dir != "" {
		runningJobCgroups.Store(filepath.Clean(dir), jobID)
	}
}

// jobsMemPressure is each running job's own memory pressure (PSI some
// avg10), by id, where it is 1% or more.
func jobsMemPressure() map[string]float64 {
	var out map[string]float64
	runningJobCgroups.Range(func(k, v any) bool {
		id, _ := v.(string)
		if id == "" {
			return true
		}
		if avg10, _, ok := readPSI(filepath.Join(k.(string), "memory.pressure")); ok && avg10 >= 1 && avg10 > out[id] {
			if out == nil {
				out = map[string]float64{}
			}
			out[id] = avg10
		}
		return true
	})
	return out
}

func dropRunningJobCgroup(dir string) {
	if dir != "" {
		runningJobCgroups.Delete(filepath.Clean(dir))
	}
}

// jobPressureDirs lists the cgroups under root that hold Takt's jobs: the
// container slice, every user's takt-jobs.slice, and each running job's
// own cgroup. Only those that exist.
func jobPressureDirs(root string) []string {
	cands := []string{
		filepath.Join(root, "takt.slice", ContainersSlice),
		filepath.Join(root, ContainersSlice),
	}
	users, _ := filepath.Glob(filepath.Join(root, "user.slice", "user-*.slice", "user@*.service", "takt.slice", "takt-jobs.slice"))
	cands = append(cands, users...)
	runningJobCgroups.Range(func(k, _ any) bool {
		if dir := k.(string); strings.HasPrefix(dir, root+"/") {
			cands = append(cands, dir)
		}
		return true
	})
	var out []string
	for _, d := range cands {
		if _, err := os.Stat(filepath.Join(d, "memory.pressure")); err == nil {
			out = append(out, filepath.Clean(d))
		}
	}
	return out
}

// splitMemPressure divides the machine's memory pressure (PSI some avg10)
// into the part outside Takt's jobs and the jobs' own. Pressure doesn't
// add up across cgroups (two stalled at once are one stalled second for
// the machine), so each side is the most any of its cgroups reads: the
// cgroups beside the job ones, descending only into those that hold a
// job one. sessions are agent session scopes stalled at their own cap:
// like a job's, their stall is neither the machine's nor a job's, so it
// is left out. host bounds the outside figure. ok is false when there is
// no cgroup v2 tree with pressure to read; then host is all there is.
func splitMemPressure(root string, host float64, sessions ...string) (outside, jobs float64, ok bool) {
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		return host, 0, false
	}
	jobDirs := jobPressureDirs(root)
	if len(jobDirs) == 0 && len(sessions) == 0 {
		return host, 0, true
	}
	isJob := func(dir string) bool {
		for _, j := range jobDirs {
			if dir == j {
				return true
			}
		}
		return false
	}
	isSession := func(dir string) bool {
		for _, s := range sessions {
			if dir == filepath.Clean(s) {
				return true
			}
		}
		return false
	}
	holdsJob := func(dir string) bool {
		for _, j := range append(append([]string(nil), jobDirs...), sessions...) {
			if strings.HasPrefix(filepath.Clean(j), dir+"/") {
				return true
			}
		}
		return false
	}
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			child := filepath.Join(dir, e.Name())
			switch {
			case isSession(child):
			case isJob(child):
				if v, _, found := readPSI(filepath.Join(child, "memory.pressure")); found && v > jobs {
					jobs = v
				}
			case holdsJob(child):
				walk(child)
			default:
				if v, _, found := readPSI(filepath.Join(child, "memory.pressure")); found && v > outside {
					outside = v
				}
			}
		}
	}
	walk(root)
	if outside > host {
		outside = host
	}
	return outside, jobs, true
}
