//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSplitAttemptKey(t *testing.T) {
	for key, want := range map[string]string{
		"20261129-022028-83022ff1-r0": "20261129-022028-83022ff1/0",
		"20261129-022028-83022ff1-r1": "20261129-022028-83022ff1/1",
	} {
		job, att, ok := splitAttemptKey(key)
		if !ok || job+"/"+strconv.Itoa(att) != want {
			t.Fatalf("%s: got %s/%d ok=%v", key, job, att, ok)
		}
	}
	if _, _, ok := splitAttemptKey("takt-agents"); ok {
		t.Fatalf("parsed a non-job name")
	}
	if coordinatorJobID.MatchString("local-1795914006") || !coordinatorJobID.MatchString("20261129-022028-83022ff1") {
		t.Fatalf("coordinator job id pattern is wrong")
	}
}

func TestJobUnitsNameEveryUnitOfAnAttempt(t *testing.T) {
	got := strings.Join(jobUnits("20261129-022028-83022ff1", 0), " ")
	for _, want := range []string{"takt-20261129-022028-83022ff1-r0.scope", "takt-runner-20261129-022028-83022ff1-r0.service"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
	// The attempt-less name never exists; including it made systemctl refuse the whole stop.
	if strings.Contains(got, "takt-20261129-022028-83022ff1.scope") {
		t.Fatalf("jobUnits names a unit that never exists: %s", got)
	}
}

func TestParseProcListAndDescendants(t *testing.T) {
	procs := parseProcList("  10 1 10 100 0.0 Sun Nov 29 08:00:01 2026\n  11 10 10 200 1.5 Sun Nov 29 08:00:02 2026\n  12 11 12 300 0.0 Sun Nov  9 08:00:03 2026\n  13 1 13 1 0.0 Sun Nov 29 08:00:04 2026\n")
	if len(procs) != 4 || procs[12].start != "Sun Nov 9 08:00:03 2026" {
		t.Fatalf("procs: %+v", procs)
	}
	if _, ok := parsePSStart(procs[12].start); !ok {
		t.Fatalf("could not parse ps start %q", procs[12].start)
	}
	d := descendants(procs, 10)
	if len(d) != 2 {
		t.Fatalf("descendants of 10: %+v", d)
	}
}

func TestReapStopsOnlyForgottenAttempts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	oldBases := cgroupBases
	cgroupBases = func() []string { return nil } // never look at this machine's real scopes
	defer func() { cgroupBases = oldBases }()
	// Nor its real containers: with them, every test run stopped the Takt
	// job containers and sidecars running on the machine (a Chat with Work
	// shard lost its Postgres mid-run).
	oldContainers := ReapContainers
	ReapContainers = nil
	defer func() { ReapContainers = oldContainers }()
	oldVMs := ReapMacVMs
	ReapMacVMs = nil
	defer func() { ReapMacVMs = oldVMs }()

	start := func(job string) (string, int) {
		dir := JobRuntimeDir(job, 0)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "req.json"), []byte("{}"), 0o600)
		cmd := exec.Command("sleep", "300")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = cmd.Wait() }()
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
		t.Cleanup(func() { _ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL) })
		return dir, cmd.Process.Pid
	}
	_, forgotten := start("20991231-000000-0000dead")
	_, running := start("20991231-000000-0000beef")
	_, fallback := start("local-1795914006")

	res := Reap(map[string]bool{"20991231-000000-0000beef-r0": true}, 0, "")
	if len(res.Reaped) != 1 || res.Reaped[0] != "20991231-000000-0000dead-r0" {
		t.Fatalf("reaped %v", res.Reaped)
	}
	time.Sleep(200 * time.Millisecond)
	if processRunning(forgotten) {
		t.Fatalf("forgotten job survived the reaper")
	}
	if !processRunning(running) || !processRunning(fallback) {
		t.Fatalf("reaper stopped a job it was told to keep, or a takt run fallback")
	}

	// A young attempt is left alone even when unknown (it may have just started).
	_, young := start("20991231-000000-0000cafe")
	if res := Reap(map[string]bool{}, time.Hour, ""); len(res.Reaped) != 0 || !processRunning(young) {
		t.Fatalf("reaped an attempt inside the grace period: %v", res.Reaped)
	}
}

// A coordinator reaps only the jobs it started. A test coordinator on the
// coordinator's machine (its own HOME, state and ports, but the same systemd
// manager and Docker daemon) once came up with no jobs, so its first reap
// stopped every job on the machine and removed every job container: its
// keep list was empty and it took every takt-runner unit and labelled
// container for its own.
func TestReapLeavesJobsAnotherCoordinatorStarted(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	cgroups := t.TempDir()
	oldBases := cgroupBases
	cgroupBases = func() []string { return []string{cgroups} }
	defer func() { cgroupBases = oldBases }()
	var containers []string
	oldContainers := ReapContainers
	defer func() { ReapContainers = oldContainers }()
	oldVMs := ReapMacVMs
	ReapMacVMs = nil
	defer func() { ReapMacVMs = oldVMs }()
	oldWin := ReapWindowsVMs
	ReapWindowsVMs = nil
	defer func() { ReapWindowsVMs = oldWin }()

	sleeper := func() int {
		cmd := exec.Command("sleep", "300")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = cmd.Wait() }()
		t.Cleanup(func() { _ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL) })
		time.Sleep(100 * time.Millisecond)
		return cmd.Process.Pid
	}
	// started runs an attempt this worker started, for the coordinator owner.
	started := func(job, owner string) int {
		dir := JobRuntimeDir(job, 0)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		req, _ := json.Marshal(ExecRequest{JobID: job, Owner: owner})
		_ = os.WriteFile(filepath.Join(dir, "req.json"), req, 0o600)
		pid := sleeper()
		_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(pid)), 0o600)
		return pid
	}
	const (
		mine      = "20991231-000000-0000a001"
		legacy    = "20991231-000000-0000a002" // started before owners were recorded
		theirs    = "20991231-000000-0000b001" // the other coordinator's, in this HOME
		elsewhere = "20991231-000000-0000b002" // the other coordinator's, seen only as a unit
	)
	mineP := started(mine, "me")
	legacyP := started(legacy, "")
	theirsP := started(theirs, "them")
	// A runner unit of a job whose runtime directory is under another HOME:
	// only the shared systemd manager shows it.
	unit := filepath.Join(cgroups, "takt-runner-"+elsewhere+"-r0.service")
	if err := os.MkdirAll(unit, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(unit, "cgroup.procs"), []byte("1\n"), 0o644)

	ReapContainers = func(reapable func(string) bool) {
		for _, id := range []string{mine, legacy, theirs, elsewhere, "20991231-000000-0000c001"} {
			if reapable(id) {
				containers = append(containers, id)
			}
		}
	}
	res := Reap(map[string]bool{}, 0, "me")
	sort.Strings(res.Reaped)
	if want := []string{mine + "-r0", legacy + "-r0"}; !reflect.DeepEqual(res.Reaped, want) {
		t.Fatalf("reaped %v, want %v", res.Reaped, want)
	}
	sort.Strings(containers)
	if want := []string{mine, legacy}; !reflect.DeepEqual(containers, want) {
		t.Fatalf("containers reaped for %v, want only %v", containers, want)
	}
	time.Sleep(200 * time.Millisecond)
	if processRunning(mineP) || processRunning(legacyP) {
		t.Fatal("the coordinator's own forgotten jobs survived the reaper")
	}
	if !processRunning(theirsP) {
		t.Fatal("reaped a job another coordinator started")
	}
	if _, err := os.Stat(filepath.Join(unit, "cgroup.kill")); err == nil {
		t.Fatal("killed the cgroup of a job this worker never started")
	}
}

// processRunning treats zombies as gone (a killed child the test has not waited for yet).
func processRunning(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// The reaper takes a job's Windows VM by attempt: an earlier attempt of a
// job the coordinator still runs (retried, here or elsewhere) goes, the
// current one stays, and so do another coordinator's and one that only
// just started.
func TestReapTakesWindowsVMsOfOldAttempts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	oldBases := cgroupBases
	cgroupBases = func() []string { return []string{t.TempDir()} }
	defer func() { cgroupBases = oldBases }()
	oldContainers, oldMac, oldWin := ReapContainers, ReapMacVMs, ReapWindowsVMs
	defer func() { ReapContainers, ReapMacVMs, ReapWindowsVMs = oldContainers, oldMac, oldWin }()
	ReapContainers, ReapMacVMs = nil, nil
	var reapable func(string, int) bool
	ReapWindowsVMs = func(f func(string, int) bool) { reapable = f }

	const mine, theirs, fresh = "20991231-000000-0000a001", "20991231-000000-0000b001", "20991231-000000-0000c001"
	vm := func(job string, attempt int, owner string, age time.Duration) {
		dir := JobRuntimeDir(job, attempt)
		_ = os.MkdirAll(dir, 0o700)
		raw, _ := json.Marshal(map[string]any{"job_id": job, "attempt": attempt, "owner": owner, "windows_vm": true})
		p := filepath.Join(dir, "req.json")
		_ = os.WriteFile(p, raw, 0o600)
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
	}
	vm(mine, 0, "me", time.Hour)
	vm(mine, 1, "me", time.Hour)
	vm(theirs, 0, "other", time.Hour)
	vm(fresh, 0, "me", 0)
	Reap(map[string]bool{mine + "-r1": true}, time.Minute, "me")
	for _, c := range []struct {
		job     string
		attempt int
		want    bool
	}{{mine, 0, true}, {mine, 1, false}, {theirs, 0, false}, {fresh, 0, false}} {
		if got := reapable(c.job, c.attempt); got != c.want {
			t.Errorf("%s r%d: reapable %v, want %v", c.job, c.attempt, got, c.want)
		}
	}
}

// fakeEngine has containers of jobs, "<job> <attempt>" to its id, and drops
// the ones it is told to remove.
func fakeEngine(ctrs map[string]string) dockerEngine {
	return func(_ context.Context, args ...string) (string, error) {
		var out []string
		switch line := strings.Join(args, " "); {
		case args[0] == "ps" && strings.Contains(line, "--format"):
			for key := range ctrs {
				out = append(out, strings.Fields(key)[0])
			}
		case args[0] == "ps":
			for key, id := range ctrs {
				job, attempt, _ := strings.Cut(key, " ")
				if strings.Contains(line, "label=takt.job="+job) && (!strings.Contains(line, "takt.attempt=") || strings.HasSuffix(line, "takt.attempt="+attempt)) {
					out = append(out, id)
				}
			}
		case args[0] == "rm":
			for key, id := range ctrs {
				if slices.Contains(args, id) {
					delete(ctrs, key)
				}
			}
		}
		return strings.Join(out, "\n"), nil
	}
}

// A Mac runs its container jobs in its Linux VM, on an engine of their own:
// a job canceled there built on for 20 minutes, in the cargo target dir the
// next job had by then.
func TestStoppingAJobReachesEveryEngine(t *testing.T) {
	const canceled, live = "20261226-180400-94559f15", "20261226-181008-446fd0db"
	host := map[string]string{}
	vm := map[string]string{canceled + " 0": "c0", canceled + " 1": "c1", live + " 0": "c2"}
	was := jobEngines
	t.Cleanup(func() { jobEngines = was })
	jobEngines = func() []dockerEngine { return []dockerEngine{fakeEngine(host), fakeEngine(vm)} }

	StopContainers(canceled, 0)
	if _, up := vm[canceled+" 0"]; up || len(vm) != 2 {
		t.Fatalf("after stopping attempt 0 the VM has %v", vm)
	}
	// What a stop missed goes with the leftovers; a job still wanted stays.
	ReapContainers(func(job string) bool { return job != live })
	if _, up := vm[live+" 0"]; !up || len(vm) != 1 {
		t.Fatalf("after the leftovers went the VM has %v", vm)
	}
}
