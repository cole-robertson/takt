//go:build !windows

package sysinstall

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"takt.now/takt/internal/paths"
)

func fakeJobDir(t *testing.T, root, key, jobID string, attempt, pid int, done bool) {
	t.Helper()
	dir := filepath.Join(root, key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	req, _ := json.Marshal(map[string]any{"job_id": jobID, "attempt": attempt})
	_ = os.WriteFile(filepath.Join(dir, "req.json"), req, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(itoa(pid)), 0o600)
	if done {
		_ = os.WriteFile(filepath.Join(dir, "result.json"), []byte(`{}`), 0o600)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// The jobs still running in a per-user install: no result yet, and a
// runner that lives.
func TestRunningJobsIn(t *testing.T) {
	root := t.TempDir()
	fakeJobDir(t, root, "j1-r0", "j1", 0, 101, false) // runs
	fakeJobDir(t, root, "j2-r0", "j2", 0, 102, true)  // finished
	fakeJobDir(t, root, "j3-r1", "j3", 1, 103, false) // its runner died
	got := runningJobsIn(root, func(pid int, _ time.Time) bool { return pid == 101 || pid == 102 })
	if len(got) != 1 || got[0].JobID != "j1" || got[0].Key != "j1-r0" || got[0].PID != 101 {
		t.Fatalf("%+v", got)
	}
	if runningJobsIn(filepath.Join(root, "none"), runnerAlive) != nil {
		t.Fatal("jobs in a folder that isn't there")
	}
}

// A runtime directory left by a runner killed before a reboot names a pid
// that another process holds now: that is no running job. takt setup on a
// joined machine waited 10 minutes for one, then signalled that process and
// its process group (the person's ssh session, in the Linux trial).
func TestRunningJobsInSkipsAReusedPID(t *testing.T) {
	root := t.TempDir()
	me := os.Getpid() // alive, and started long after the stale pid file
	fakeJobDir(t, root, "stale-r0", "stale", 0, me, false)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "stale-r0", "pid"), old, old); err != nil {
		t.Fatal(err)
	}
	if got := runningJobsIn(root, runnerAlive); len(got) != 0 {
		t.Fatalf("a reused pid counted as the job's runner: %+v", got)
	}

	// A runner that wrote its pid file as it started still counts.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	fakeJobDir(t, root, "live-r0", "live", 0, cmd.Process.Pid, false)
	got := runningJobsIn(root, runnerAlive)
	if len(got) != 1 || got[0].JobID != "live" {
		t.Fatalf("the live runner wasn't found: %+v", got)
	}
}

func TestStartedWhenWritten(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		written time.Duration
		want    bool
	}{{0, true}, {2 * time.Second, true}, {-2 * time.Second, true}, {-time.Hour, false}, {time.Hour, false}} {
		if got := startedWhenWritten(now, now.Add(c.written)); got != c.want {
			t.Errorf("pid file written %v after the start: %v, want %v", c.written, got, c.want)
		}
	}
}

func TestParseProcStart(t *testing.T) {
	stat := "4242 (my (odd) cmd) S 1 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 12345 1000 50 18446744073709551615"
	got, ok := parseProcStart(stat, "cpu  1 2 3\nbtime 1700000000\nprocesses 9\n")
	if want := time.Unix(1700000000, 0).Add(123450 * time.Millisecond); !ok || !got.Equal(want) {
		t.Fatalf("got %v %v, want %v", got, ok, want)
	}
	if _, ok := parseProcStart("garbage", "btime 1"); ok {
		t.Fatal("parsed garbage")
	}
}

// The record lands in the system state, and runtime directories that came
// along with a moved cache go, so the system's worker never follows them.
func TestRecordMovedJobs(t *testing.T) {
	sys := paths.System{Account: "no-such-account-takt", State: t.TempDir(), Cache: t.TempDir()}
	stale := filepath.Join(sys.Cache, "jobs", "j1-r0")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	moved := []MovedJob{{JobID: "j1", How: "requeue"}, {JobID: "j2", How: "left", Detail: "systemctl --user stop ..."}}
	_ = RecordMovedJobs(sys, moved, []string{"j1-r0", "../escape"}) // Own fails without the account: the record stays
	if exists(stale) {
		t.Fatal("the moved runtime directory is still in the system cache")
	}
	raw, err := os.ReadFile(filepath.Join(sys.State, MovedJobsFile))
	if err != nil {
		t.Fatal(err)
	}
	var got []MovedJob
	if json.Unmarshal(raw, &got) != nil || len(got) != 2 || got[1].How != "left" {
		t.Fatalf("%s", raw)
	}
	if RecordMovedJobs(sys, nil, nil) != nil {
		t.Fatal("nothing to record")
	}
}
