//go:build !windows

package worker

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCgroup makes a cgroup directory with a memory.events file.
func fakeCgroup(t *testing.T, dir string, kills int) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeOOMEvents(t, dir, kills)
	return dir
}

func writeOOMEvents(t *testing.T, dir string, kills int) {
	t.Helper()
	events := fmt.Sprintf("low 0\nhigh 0\nmax 12\noom 3\noom_kill %d\noom_group_kill 0\n", kills)
	if err := os.WriteFile(filepath.Join(dir, "memory.events"), []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fastOOMPoll(t *testing.T) {
	old := oomPollInterval
	oomPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { oomPollInterval = old })
}

func TestReadOOMKills(t *testing.T) {
	dir := fakeCgroup(t, t.TempDir(), 2)
	if got := readOOMKills(dir); got != 2 {
		t.Fatalf("got %d kills, want 2", got)
	}
	if got := readOOMKills(filepath.Join(dir, "gone")); got != 0 {
		t.Fatalf("a cgroup that is gone has %d kills", got)
	}
	if got := readOOMKills(""); got != 0 {
		t.Fatalf("no cgroup has %d kills", got)
	}
}

func TestOOMWatchSaysSoAsItHappens(t *testing.T) {
	fastOOMPoll(t)
	dir := fakeCgroup(t, t.TempDir(), 0)
	var out bytes.Buffer
	log := &lockedWriter{w: &out}
	w := watchOOMKills(func() string { return dir }, 4096, log)
	writeOOMEvents(t, dir, 2)
	deadline := time.Now().Add(5 * time.Second)
	for {
		log.mu.Lock()
		said := out.String()
		log.mu.Unlock()
		if strings.Contains(said, "takt: 2 processes in this job were killed at its memory cap (4G)") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not said while the job runs: %q", said)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The cgroup is gone by the end: the count stands as last read.
	if got := w.stop(0); got != 2 {
		t.Fatalf("stop says %d kills, want 2", got)
	}
	if n := strings.Count(out.String(), "killed at its memory cap"); n != 1 {
		t.Fatalf("said %d times: %q", n, out.String())
	}
}

func TestOOMKillsSentenceSaysOneProcess(t *testing.T) {
	if got := oomKillsSentence(1, 1536); got != "1 process in this job was killed at its memory cap (1.5G)" {
		t.Fatalf("got %q", got)
	}
}

func TestSettleOOMKills(t *testing.T) {
	// Failed with processes killed at the cap: a cap hit, retried with more.
	res := ExecResult{ExitCode: 1, PeakMemMB: 3000}
	var out bytes.Buffer
	settleOOMKills(&res, 2, 4096, &out)
	if res.ExitCode != 137 || res.FailReason != "killed: memory cap 4G reached (2 processes killed)" || res.OOMKills != 2 || res.PeakMemMB != 4096 {
		t.Fatalf("failed job: %+v", res)
	}
	if !strings.Contains(out.String(), "takt: killed: memory cap 4G reached (2 processes killed)") {
		t.Fatalf("log: %q", out.String())
	}

	// Passed all the same: it stays passed, and says so.
	res = ExecResult{ExitCode: 0, PeakMemMB: 3000}
	out.Reset()
	settleOOMKills(&res, 1, 4096, &out)
	if res.ExitCode != 0 || res.FailReason != "" || res.OOMKills != 1 || res.PeakMemMB != 3000 {
		t.Fatalf("passed job: %+v", res)
	}
	if !strings.Contains(out.String(), "the job passed, but 1 process in this job was killed at its memory cap (4G)") {
		t.Fatalf("log: %q", out.String())
	}

	// Timed out after a kill (a runner waiting on a dead worker): the cap.
	res = ExecResult{ExitCode: 124, InfraError: "timeout"}
	settleOOMKills(&res, 1, 4096, nil)
	if res.InfraError != "" || !strings.HasPrefix(res.FailReason, "killed: memory cap ") {
		t.Fatalf("timed out job: %+v", res)
	}

	// No kills, or no cap: nothing changes.
	res = ExecResult{ExitCode: 1}
	settleOOMKills(&res, 0, 4096, nil)
	settleOOMKills(&res, 3, 0, nil)
	if res != (ExecResult{ExitCode: 1}) {
		t.Fatalf("changed without kills at a cap: %+v", res)
	}
}

// execWithFakeCgroup runs command in place, as a --here job does, with its
// cgroup a fake one at dir.
func execWithFakeCgroup(t *testing.T, dir, command string) (ExecResult, string) {
	t.Helper()
	fastOOMPoll(t)
	oldScopes, oldDir := systemdScopes, jobCgroupDir
	systemdScopes = func() bool { return false }
	jobCgroupDir = func(string, string) string { return dir }
	t.Cleanup(func() { systemdScopes, jobCgroupDir = oldScopes, oldDir })
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "oom-test", Command: command, WorkDir: t.TempDir(), MemMB: 4096}, &out)
	return res, out.String()
}

func TestExecStopsTheWholeJobAtItsFirstOOMKill(t *testing.T) {
	dir := fakeCgroup(t, filepath.Join(t.TempDir(), "takt-oom-test-r0.scope"), 0)
	// Two test workers are killed at the cap; the runner would go on (and
	// start more for the kernel to kill), and is stopped with them.
	cmd := fmt.Sprintf(`echo "oom_kill 2" > %s/memory.events; sleep 5; echo "2 failures"; exit 1`, dir)
	start := time.Now()
	res, out := execWithFakeCgroup(t, dir, cmd)
	if res.ExitCode != 137 || res.FailReason != "killed: memory cap 4G reached (2 processes killed)" || res.OOMKills != 2 || res.InfraError != "" {
		t.Fatalf("got %+v: %s", res, out)
	}
	if time.Since(start) > 4*time.Second || strings.Contains(out, "2 failures") {
		t.Fatalf("the job went on after the kill: %q", out)
	}
	said := strings.Index(out, "takt: 2 processes in this job were killed at its memory cap (4G)")
	stopping := strings.Index(out, "takt: stopping the whole job at its memory cap")
	if said < 0 || stopping < said {
		t.Fatalf("the kills weren't said as they happened: %q", out)
	}
}

// Even a job that would have passed is stopped: with a process missing,
// its result can't be trusted.
func TestExecDoesNotLetAJobPassAfterAnOOMKill(t *testing.T) {
	dir := fakeCgroup(t, filepath.Join(t.TempDir(), "takt-oom-test-r0.scope"), 0)
	cmd := fmt.Sprintf(`echo "oom_kill 1" > %s/memory.events; sleep 5; exit 0`, dir)
	res, out := execWithFakeCgroup(t, dir, cmd)
	if res.ExitCode != 137 || res.OOMKills != 1 || !strings.HasPrefix(res.FailReason, "killed: memory cap 4G reached") {
		t.Fatalf("got %+v: %s", res, out)
	}
}

func TestOOMWatchStopsTheJobOnceAtTheFirstKill(t *testing.T) {
	fastOOMPoll(t)
	dir := fakeCgroup(t, t.TempDir(), 0)
	var mu sync.Mutex
	stops := 0
	w := watchMemCap(func() string { return dir }, 2048, nil, nil, func() { mu.Lock(); stops++; mu.Unlock() })
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if stops != 0 {
		t.Fatalf("stopped with no kill")
	}
	mu.Unlock()
	writeOOMEvents(t, dir, 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := stops
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not stopped at the first kill")
		}
		time.Sleep(10 * time.Millisecond)
	}
	writeOOMEvents(t, dir, 7) // the kernel goes on until the stop lands
	time.Sleep(50 * time.Millisecond)
	if got := w.stop(9); got != 9 {
		t.Fatalf("stop says %d kills", got)
	}
	if stops != 1 {
		t.Fatalf("stopped %d times", stops)
	}
}

// A job that ended before its kill was read isn't stopped again.
func TestOOMWatchStopsNothingAfterTheJobEnded(t *testing.T) {
	dir := fakeCgroup(t, t.TempDir(), 0)
	stopped := false
	w := watchMemCap(func() string { return dir }, 2048, nil, nil, func() { stopped = true })
	if got := w.stop(3); got != 3 || stopped {
		t.Fatalf("got %d kills, stopped %v", got, stopped)
	}
}

func TestSetOOMGroupWritesOnlyAnExistingFile(t *testing.T) {
	dir := t.TempDir()
	setOOMGroup(dir) // a fake cgroup without the file: nothing is created
	if _, err := os.Stat(filepath.Join(dir, "memory.oom.group")); !os.IsNotExist(err) {
		t.Fatalf("created memory.oom.group: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.oom.group"), []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}
	setOOMGroup(dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "memory.oom.group")); string(b) != "1" {
		t.Fatalf("memory.oom.group = %q", b)
	}
}

func TestExecWithoutKillsIsAnOrdinaryFailure(t *testing.T) {
	dir := fakeCgroup(t, filepath.Join(t.TempDir(), "takt-oom-test-r0.scope"), 0)
	res, out := execWithFakeCgroup(t, dir, `exit 1`)
	if res.ExitCode != 1 || res.FailReason != "" || res.OOMKills != 0 || strings.Contains(out, "killed at its memory cap") {
		t.Fatalf("got %+v: %s", res, out)
	}
}

func TestCgroupDirForFindsAContainerInTaktSlice(t *testing.T) {
	root := t.TempDir()
	old := cgroupRoot
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot = old })
	id := "0123abcd"
	if got := cgroupDirFor(id); got != "" {
		t.Fatalf("found %q before the container started", got)
	}
	// Docker's systemd driver puts a --cgroup-parent=takt-containers.slice
	// container in takt.slice/takt-containers.slice.
	dir := fakeCgroup(t, filepath.Join(root, "takt.slice", ContainersSlice, "docker-"+id+".scope"), 2)
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := cgroupDirFor(id); got != dir {
		t.Fatalf("got %q, want %q", got, dir)
	}
	fastOOMPoll(t)
	var out bytes.Buffer
	log := &lockedWriter{w: &out}
	w := watchOOMKills(func() string { return cgroupDirFor(id) }, 2048, log)
	time.Sleep(100 * time.Millisecond)
	if got := w.stop(readOOMKills(cgroupDirFor(id))); got != 2 || !strings.Contains(out.String(), "2 processes in this job were killed at its memory cap (2G)") {
		t.Fatalf("got %d kills: %q", got, out.String())
	}
}

// A real --here job under systemd: a child reaches the scope's cap, and
// the whole job is stopped as a cap hit. A real kill alarms whoever sits at the machine (the
// desktop says an app was closed), so it runs only when asked for.
func TestExecSeesAChildKilledAtTheScopesCap(t *testing.T) {
	if os.Getenv("TAKT_REAL_OOM_TEST") == "" {
		t.Skip("set TAKT_REAL_OOM_TEST=1 to have the kernel kill a process for real")
	}
	if !hasSystemdUser() {
		t.Skip("jobs run in scopes only under systemd")
	}
	uid := os.Getuid()
	ctl, err := os.ReadFile(fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/cgroup.subtree_control", uid, uid))
	if err != nil || !strings.Contains(string(ctl), "memory") {
		t.Skip("the user's systemd has no memory controller to cap a scope with")
	}
	fastOOMPoll(t)
	run := func(exit int) (ExecResult, string) {
		var out bytes.Buffer
		res := Exec(context.Background(), ExecRequest{
			JobID: fmt.Sprintf("partial-oom-test-%d-%d", exit, time.Now().UnixNano()),
			// The child asks for far more than the cap and is the one killed.
			Command: fmt.Sprintf(`(echo 1000 > /proc/self/oom_score_adj; x=$(head -c 300000000 /dev/zero | tr '\0' a); echo survived); sleep 1; exit %d`, exit),
			WorkDir: t.TempDir(), MemMB: 64, TimeoutSec: 60,
		}, &out)
		return res, out.String()
	}
	for _, exit := range []int{1, 0} {
		res, out := run(exit)
		if res.ExitCode != 137 || !strings.HasPrefix(res.FailReason, "killed: memory cap 64M reached") || strings.Contains(out, "survived") {
			t.Fatalf("job exiting %d: %+v: %s", exit, res, out)
		}
	}
}
