//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSplitAttemptKey(t *testing.T) {
	for key, want := range map[string]string{
		"20261129-022028-83022ff1-r0":      "20261129-022028-83022ff1/0",
		"20261129-022028-83022ff1-prep-r1": "20261129-022028-83022ff1/1",
		"20261129-022028-83022ff1-mise-r0": "20261129-022028-83022ff1/0",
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
	for _, want := range []string{"takt-20261129-022028-83022ff1-r0.scope", "takt-20261129-022028-83022ff1-prep-r0.scope", "takt-runner-20261129-022028-83022ff1-r0.service"} {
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

// A job that daemonizes a child (pg_ctl start, setsid, nohup) must still lose
// that child when it is stopped, after the child has left its process group
// and its parent has exited.
func TestStopKillsDaemonThatLeftTheJobTree(t *testing.T) {
	setsid := "setsid"
	if _, err := exec.LookPath("setsid"); err != nil {
		if _, err := exec.LookPath("perl"); err != nil {
			t.Skip("neither setsid nor perl installed")
		}
		setsid = `perl -MPOSIX -e 'POSIX::setsid(); exec @ARGV' --` // macOS has no setsid(1)
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "daemon.pid")
	leader := exec.Command("sh", "-c", setsid+" sh -c 'echo $$ > "+pidFile+"; exec sleep 300' & sleep 300")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-leader.Process.Pid, syscall.SIGKILL); _ = leader.Wait() }()
	var daemon int
	for i := 0; i < 50 && daemon == 0; i++ {
		time.Sleep(50 * time.Millisecond)
		if raw, err := os.ReadFile(pidFile); err == nil {
			daemon, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
	}
	if daemon <= 0 {
		t.Fatalf("daemon did not start")
	}
	defer syscall.Kill(daemon, syscall.SIGKILL)

	tracker := newJobTreeTracker(dir, leader.Process.Pid)
	tracker.sample(listProcs())

	// The job's own process group ends; the daemon is reparented and lives on.
	_ = syscall.Kill(-leader.Process.Pid, syscall.SIGKILL)
	_ = leader.Wait()
	if syscall.Kill(daemon, 0) != nil {
		t.Fatalf("daemon died with its job's group; test does not exercise the escape")
	}

	stopRuntimeDirProcesses(dir)
	for i := 0; i < 40; i++ {
		if !processRunning(daemon) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("daemon %d survived Stop", daemon)
}

func TestReapStopsOnlyForgottenAttempts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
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
		p := listProcs()[cmd.Process.Pid]
		_ = os.WriteFile(filepath.Join(dir, trackedPIDsFile), []byte(strconv.Itoa(p.pid)+" "+p.start+"\n"), 0o600)
		t.Cleanup(func() { _ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL) })
		return dir, cmd.Process.Pid
	}
	_, forgotten := start("20991231-000000-0000dead")
	_, running := start("20991231-000000-0000beef")
	_, fallback := start("local-1795914006")

	res := Reap(map[string]bool{"20991231-000000-0000beef-r0": true}, 0)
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
	if res := Reap(map[string]bool{}, time.Hour); len(res.Reaped) != 0 || !processRunning(young) {
		t.Fatalf("reaped an attempt inside the grace period: %v", res.Reaped)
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
