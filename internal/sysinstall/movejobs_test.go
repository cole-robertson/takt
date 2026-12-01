//go:build !windows

package sysinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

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
	got := runningJobsIn(root, func(pid int) bool { return pid == 101 || pid == 102 })
	if len(got) != 1 || got[0].JobID != "j1" || got[0].Key != "j1-r0" || got[0].PID != 101 {
		t.Fatalf("%+v", got)
	}
	if runningJobsIn(filepath.Join(root, "none"), pidAlive) != nil {
		t.Fatal("jobs in a folder that isn't there")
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
