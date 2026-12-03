//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// A cancelled job's TERM trap left its file behind: it was killed
// outright. A stopped job gets TERM, so its trap runs, and KILL only for
// what is still there StopGrace later.
func TestTermThenKillLetsTrapsRun(t *testing.T) {
	old := StopGrace
	StopGrace = 500 * time.Millisecond
	t.Cleanup(func() { StopGrace = old })
	dir := t.TempDir()
	left := filepath.Join(dir, "token")
	ignored := filepath.Join(dir, "ignored")

	run := func(script string) (*exec.Cmd, chan error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		time.Sleep(200 * time.Millisecond) // its trap is set
		return cmd, done
	}

	cmd, done := run(`touch ` + left + `; trap 'rm -f ` + left + `; exit 143' TERM; while :; do sleep 0.05; done`)
	if err := termThenKill(-cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped")
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("its trap didn't run: %v", err)
	}

	// One that ignores TERM is killed once its grace is up.
	start := time.Now()
	cmd, done = run(`trap '' TERM; touch ` + ignored + `; while :; do sleep 0.05; done`)
	_ = termThenKill(-cmd.Process.Pid)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not killed after its grace")
	}
	if d := time.Since(start); d < StopGrace {
		t.Fatalf("killed after %s, before its grace", d)
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("ended %v", cmd.ProcessState)
	}
}

func TestStopArgsGiveContainersTheirGrace(t *testing.T) {
	if got := stopArgs("a", "b"); !slices.Equal(got, []string{"stop", "--time", "10", "a", "b"}) {
		t.Fatalf("%q", got)
	}
}

// The job's scope gets the same grace when Takt stops it.
func TestScopeArgsGiveTheScopeItsGrace(t *testing.T) {
	old := systemdVersion
	systemdVersion = func() int { return 262 }
	defer func() { systemdVersion = old }()
	if got := scopeArgs(ExecRequest{JobID: "j", Command: "true", Cores: 1}, "takt-j-r0"); !slices.Contains(got, "TimeoutStopSec=10s") {
		t.Fatalf("%q", got)
	}
}
