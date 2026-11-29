//go:build !windows

package worker

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Stopping a job must take everything it started with it, including
// daemons that left its process group (pg_ctl start, nohup, setsid):
//
//   - Linux with systemd: every scope and runner service of the job is
//     stopped one unit at a time (a single `systemctl stop a b c` refuses the
//     whole list when one unit is not loaded, which left every cancelled job
//     running), then any cgroup still holding processes is killed with
//     cgroup.kill.
//   - Elsewhere (macOS): the runner's process group, the job's process
//     group, every process the runner's watcher saw descend from the job
//     (tracked.pids, kept even after a daemon is reparented to launchd), and
//     the current descendants of the runner.

// trackedPIDsFile lists "pid start" lines of every process seen in a job's tree.
const trackedPIDsFile = "tracked.pids"

// Stop terminates every attempt of a job and everything it started.
func Stop(jobID string) error {
	defer StopContainers(jobID, -1)
	return stopJob(sanitizeUnit(jobID), -1)
}

// StopAttempt terminates one attempt of a job and everything it started.
func StopAttempt(jobID string, attempt int) error {
	defer StopContainers(jobID, attempt)
	return stopJob(sanitizeUnit(jobID), attempt)
}

func stopJob(clean string, attempt int) error {
	if hasSystemdUser() {
		for _, unit := range jobUnits(clean, attempt) {
			_ = exec.Command("systemctl", "--user", "stop", unit).Run()
		}
		for _, cg := range jobCgroupDirs(clean, attempt) {
			if cgroupHasProcs(cg) {
				_ = os.WriteFile(filepath.Join(cg, "cgroup.kill"), []byte("1"), 0o644)
			}
		}
	}
	for _, dir := range jobRuntimeDirs(clean, attempt) {
		stopRuntimeDirProcesses(dir)
	}
	return nil
}

// jobUnits names every systemd unit an attempt can run in: the job scope, the
// mise and prepare scopes, and the detached runner service. With attempt < 0
// it returns globs covering every attempt; systemctl accepts a glob that
// matches nothing.
func jobUnits(clean string, attempt int) []string {
	att := "*"
	if attempt >= 0 {
		att = strconv.Itoa(attempt)
	}
	return []string{
		fmt.Sprintf("takt-%s-r%s.scope", clean, att),
		fmt.Sprintf("takt-%s-prep-r%s.scope", clean, att),
		fmt.Sprintf("takt-%s-mise-r%s.scope", clean, att),
		fmt.Sprintf("takt-runner-%s-r%s.service", clean, att),
	}
}

// cgroupBases lists the cgroup directories that hold Takt job scopes and
// runner services (a variable so tests never scan the real machine's).
var cgroupBases = func() []string {
	uid := os.Getuid()
	user := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service", uid, uid)
	return []string{
		filepath.Join(user, "takt.slice", "takt-jobs.slice"),
		filepath.Join(user, "takt-jobs.slice"),
		filepath.Join(user, "takt.slice"),
	}
}

func jobCgroupDirs(clean string, attempt int) []string {
	var out []string
	for _, base := range cgroupBases() {
		for _, pattern := range jobUnits(clean, attempt) {
			matches, _ := filepath.Glob(filepath.Join(base, pattern))
			out = append(out, matches...)
		}
	}
	return out
}

func cgroupHasProcs(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	return err == nil && strings.TrimSpace(string(data)) != ""
}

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

// stopRuntimeDirProcesses signals the runner and every process of its job
// tree: SIGTERM first, SIGKILL for whatever is left two seconds later.
func stopRuntimeDirProcesses(dir string) {
	targets := runtimeDirTargets(dir)
	if len(targets.pids) == 0 && len(targets.groups) == 0 {
		return
	}
	signalAll := func(sig syscall.Signal) {
		for _, g := range targets.groups {
			_ = syscall.Kill(-g, sig)
		}
		for _, p := range targets.pids {
			_ = syscall.Kill(p, sig)
		}
	}
	signalAll(syscall.SIGTERM)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !targets.anyAlive() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	signalAll(syscall.SIGKILL)
}

type stopTargets struct {
	pids   []int
	groups []int
}

func (t stopTargets) anyAlive() bool {
	for _, p := range t.pids {
		if syscall.Kill(p, 0) == nil {
			return true
		}
	}
	for _, g := range t.groups {
		if syscall.Kill(-g, 0) == nil {
			return true
		}
	}
	return false
}

func runtimeDirTargets(dir string) stopTargets {
	var t stopTargets
	self := os.Getpid()
	seen := map[int]bool{self: true, 1: true, 0: true}
	addPID := func(p int) {
		if p > 1 && !seen[p] {
			seen[p] = true
			t.pids = append(t.pids, p)
		}
	}
	seenGroup := map[int]bool{}
	addGroup := func(g int) {
		if g > 1 && !seenGroup[g] && g != syscall.Getpgrp() {
			seenGroup[g] = true
			t.groups = append(t.groups, g)
		}
	}
	procs := listProcs()
	if runner := liveRunnerPID(dir, procs); runner > 0 {
		addPID(runner)
		if pg, err := syscall.Getpgid(runner); err == nil && pg == runner {
			addGroup(runner)
		}
		for _, p := range descendants(procs, runner) {
			addPID(p.pid)
			if p.pgid == p.pid {
				addGroup(p.pgid)
			}
		}
	}
	for _, tp := range readTrackedPIDs(dir) {
		p, ok := procs[tp.pid]
		if !ok || (tp.start != "" && p.start != tp.start) {
			continue // gone, or the pid now belongs to another process
		}
		addPID(p.pid)
		for _, d := range descendants(procs, p.pid) {
			addPID(d.pid)
		}
	}
	return t
}

type procInfo struct {
	pid, ppid, pgid int
	rssKB           int64
	cpuPct          float64
	start           string
}

// listProcs reads every process's ids, RSS, CPU, and start time from one ps call.
func listProcs() map[int]procInfo {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,pgid=,rss=,%cpu=,lstart=").Output()
	if err != nil {
		return nil
	}
	return parseProcList(string(out))
}

func parseProcList(out string) map[int]procInfo {
	procs := map[int]procInfo{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		pgid, e3 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		rss, _ := strconv.ParseInt(f[3], 10, 64)
		cpu, _ := strconv.ParseFloat(f[4], 64)
		procs[pid] = procInfo{pid: pid, ppid: ppid, pgid: pgid, rssKB: rss, cpuPct: cpu, start: strings.Join(f[5:], " ")}
	}
	return procs
}

// descendants returns every process below root in the parent tree.
func descendants(procs map[int]procInfo, root int) []procInfo {
	children := map[int][]procInfo{}
	for _, p := range procs {
		children[p.ppid] = append(children[p.ppid], p)
	}
	var out []procInfo
	queue := []int{root}
	seen := map[int]bool{root: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range children[cur] {
			if !seen[c.pid] {
				seen[c.pid] = true
				out = append(out, c)
				queue = append(queue, c.pid)
			}
		}
	}
	return out
}

type trackedPID struct {
	pid   int
	start string
}

func readTrackedPIDs(dir string) []trackedPID {
	f, err := os.Open(filepath.Join(dir, trackedPIDsFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []trackedPID
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		pidStr, start, _ := strings.Cut(sc.Text(), " ")
		if pid, err := strconv.Atoi(pidStr); err == nil && pid > 1 {
			out = append(out, trackedPID{pid: pid, start: start})
		}
	}
	return out
}

// jobTreeTracker remembers every process that was ever part of a job's tree
// (its process group or below it), so daemons that reparent to init or
// launchd are still found when the job is stopped. It appends new ones to
// tracked.pids in the job's runtime directory.
type jobTreeTracker struct {
	dir  string
	pgid int
	seen map[int]string
}

func newJobTreeTracker(dir string, pgid int) *jobTreeTracker {
	t := &jobTreeTracker{dir: dir, pgid: pgid, seen: map[int]string{}}
	for _, tp := range readTrackedPIDs(dir) {
		t.seen[tp.pid] = tp.start
	}
	return t
}

// sample updates the tracked set from procs and returns the tree's RSS and CPU cores.
func (t *jobTreeTracker) sample(procs map[int]procInfo) (rssMB int, cpuCores float64) {
	inTree := map[int]bool{}
	for _, p := range procs {
		if p.pgid == t.pgid {
			inTree[p.pid] = true
		}
		if start, ok := t.seen[p.pid]; ok && start == p.start {
			inTree[p.pid] = true
		}
	}
	roots := make([]int, 0, len(inTree))
	for pid := range inTree {
		roots = append(roots, pid)
	}
	for _, r := range roots {
		for _, d := range descendants(procs, r) {
			inTree[d.pid] = true
		}
	}
	var fresh []string
	var kb int64
	var pct float64
	for pid := range inTree {
		p := procs[pid]
		kb += p.rssKB
		pct += p.cpuPct
		if _, ok := t.seen[pid]; !ok {
			t.seen[pid] = p.start
			fresh = append(fresh, fmt.Sprintf("%d %s", pid, p.start))
		}
	}
	if len(fresh) > 0 && t.dir != "" {
		if f, err := os.OpenFile(filepath.Join(t.dir, trackedPIDsFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.WriteString(strings.Join(fresh, "\n") + "\n")
			_ = f.Close()
		}
	}
	return int(kb / 1024), pct / 100.0
}

// coordinatorJobID matches the ids the coordinator gives jobs
// (20261129-022028-83022ff1). Anything else, such as the local-<time> jobs
// `takt run` starts when the coordinator is down, is never reaped.
var coordinatorJobID = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)

// ReapResult lists what Reap stopped, as "<job>-r<attempt>" keys.
type ReapResult struct {
	Reaped []string `json:"reaped"`
}

// ReapContainers, when set, removes Takt job containers whose sanitized job id
// is not in keep. The container runner sets it; Reap calls it on every pass.
var ReapContainers func(keep map[string]bool)

// Reap stops every Takt job attempt on this machine whose "<job>-r<attempt>"
// key (sanitized job id) is not in keep and that started more than grace ago.
// The coordinator passes every attempt it still considers running here, so
// only work it has forgotten (cancelled, failed over, finished with
// daemons left behind) is stopped.
func Reap(keep map[string]bool, grace time.Duration) ReapResult {
	var res ReapResult
	keepJobs := map[string]bool{}
	for k := range keep {
		if job, _, ok := splitAttemptKey(k); ok {
			keepJobs[job] = true
		}
	}
	now := time.Now()
	for key, started := range localJobAttempts() {
		if keep[key] || now.Sub(started) < grace {
			continue
		}
		job, attempt, ok := splitAttemptKey(key)
		if !ok || !coordinatorJobID.MatchString(job) {
			continue // only ever touch jobs the coordinator named (not `takt run` fallbacks)
		}
		_ = StopAttempt(job, attempt)
		res.Reaped = append(res.Reaped, key)
	}
	if ReapContainers != nil {
		ReapContainers(keepJobs)
	}
	if ReapMacVMs != nil {
		ReapMacVMs(keepJobs)
	}
	return res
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

// localJobAttempts finds every job attempt with live processes on this
// machine (systemd scopes and runner services, or runtime directories whose
// runner or tracked processes are alive), keyed "<job>-r<attempt>", with the
// time it started.
func localJobAttempts() map[string]time.Time {
	out := map[string]time.Time{}
	note := func(key string, at time.Time) {
		job, attempt, ok := splitAttemptKey(key)
		if !ok {
			return
		}
		key = fmt.Sprintf("%s-r%d", job, attempt)
		if prev, ok := out[key]; !ok || at.Before(prev) {
			out[key] = at
		}
	}
	if hasSystemdUser() {
		for _, base := range cgroupBases() {
			entries, err := os.ReadDir(base)
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				var key string
				switch {
				case strings.HasPrefix(name, "takt-runner-") && strings.HasSuffix(name, ".service"):
					key = strings.TrimSuffix(strings.TrimPrefix(name, "takt-runner-"), ".service")
				case strings.HasPrefix(name, "takt-") && strings.HasSuffix(name, ".scope"):
					key = strings.TrimSuffix(strings.TrimPrefix(name, "takt-"), ".scope")
				default:
					continue
				}
				dir := filepath.Join(base, name)
				if !e.IsDir() || !cgroupHasProcs(dir) {
					continue
				}
				at := time.Now()
				if st, err := os.Stat(dir); err == nil {
					at = st.ModTime()
				}
				note(key, startedAt(key, at))
			}
		}
	}
	base := filepath.Dir(JobRuntimeDir("x", 0))
	entries, _ := os.ReadDir(base)
	var procs map[int]procInfo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "req.json")); err != nil {
			continue
		}
		if procs == nil {
			procs = listProcs()
		}
		if !runtimeDirAlive(dir, procs) {
			continue
		}
		at := time.Now()
		if st, err := os.Stat(filepath.Join(dir, "req.json")); err == nil {
			at = st.ModTime()
		}
		note(e.Name(), at)
	}
	return out
}

// startedAt prefers the attempt's req.json time (written when it was started)
// over a cgroup directory's time.
func startedAt(key string, fallback time.Time) time.Time {
	job, attempt, ok := splitAttemptKey(key)
	if !ok {
		return fallback
	}
	if st, err := os.Stat(filepath.Join(JobRuntimeDir(job, attempt), "req.json")); err == nil && st.ModTime().Before(fallback) {
		return st.ModTime()
	}
	return fallback
}

// liveRunnerPID returns the attempt's runner pid while that runner is still
// the process holding it: the runner writes its pid file as it starts, so a
// process with that pid that started at another time is someone else's.
func liveRunnerPID(dir string, procs map[int]procInfo) int {
	pid := readPIDFile(dir)
	if pid <= 1 {
		return 0
	}
	p, ok := procs[pid]
	if !ok {
		return 0
	}
	st, err := os.Stat(filepath.Join(dir, "pid"))
	if err != nil {
		return 0
	}
	if started, ok := parsePSStart(p.start); ok {
		if d := st.ModTime().Sub(started); d < -5*time.Second || d > 30*time.Second {
			return 0
		}
	}
	return pid
}

// parsePSStart parses ps's lstart ("Sun Nov 29 08:00:01 2026") in local time.
func parsePSStart(s string) (time.Time, bool) {
	t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(s), " "), time.Local)
	return t, err == nil
}

func runtimeDirAlive(dir string, procs map[int]procInfo) bool {
	if liveRunnerPID(dir, procs) > 0 {
		return true
	}
	for _, tp := range readTrackedPIDs(dir) {
		if p, ok := procs[tp.pid]; ok && (tp.start == "" || p.start == tp.start) {
			return true
		}
	}
	return false
}
