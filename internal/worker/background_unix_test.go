//go:build !windows

package worker

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// systemd-run --user finds the bus through DBUS_SESSION_BUS_ADDRESS or
// XDG_RUNTIME_DIR; a runner started without a login session has neither,
// so it is told where the bus Takt found is.
func TestWithUserBusNamesTheBusSystemdRunNeeds(t *testing.T) {
	got := withUserBus([]string{"PATH=/usr/bin"}, "/run/user/1000/bus")
	for _, want := range []string{"PATH=/usr/bin", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus", "XDG_RUNTIME_DIR=/run/user/1000"} {
		if !slices.Contains(got, want) {
			t.Errorf("%v lacks %s", got, want)
		}
	}
	mine := []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/x/bus", "XDG_RUNTIME_DIR=/x"}
	if got := withUserBus(mine, "/run/user/1000/bus"); !slices.Equal(got, mine) {
		t.Errorf("a session's own bus was replaced: %v", got)
	}
}

// An image push from a runner whose systemd-run can't reach the user bus
// ("Failed to connect to bus: No medium found", the Linux VM on a Mac)
// runs as a process of its own instead of failing, so no other machine
// has to build the same image again.
func TestStartBackgroundRunsItselfWhenTheUserBusIsUnreachable(t *testing.T) {
	oldBus, oldRun := backgroundBus, runSystemdRun
	t.Cleanup(func() { backgroundBus, runSystemdRun = oldBus, oldRun })
	backgroundBus = func() string { return "/run/user/1000/bus" }
	var asked []string
	runSystemdRun = func(env, args []string) ([]byte, error) {
		asked = env
		return []byte("Failed to connect to bus: No medium found"), errors.New("exit status 1")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "push.log")
	pid, err := startBackground(background{unit: "takt-push-x", slice: "takt.slice", log: log}, "/bin/sh", "-c", "echo pushed")
	if err != nil {
		t.Fatalf("no fallback: %v", err)
	}
	if pid <= 0 {
		t.Errorf("started no process of its own: pid %d", pid)
	}
	if !slices.Contains(asked, "XDG_RUNTIME_DIR=/run/user/1000") && os.Getenv("XDG_RUNTIME_DIR") == "" {
		t.Errorf("systemd-run wasn't told where the bus is: %v", asked)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		if strings.Contains(string(b), "pushed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the push never ran: %q", b)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Any other failure of systemd-run is reported, not run around.
	runSystemdRun = func(env, args []string) ([]byte, error) {
		return []byte("Unit takt-push-x.service already exists."), errors.New("exit status 1")
	}
	if _, err := startBackground(background{unit: "takt-push-x", slice: "takt.slice"}, "/bin/true"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("another failure: %v", err)
	}
}

// A runner the worker started itself (no systemd) is reaped when it ends:
// left a zombie it still answered kill(pid, 0), so stopping a job whose
// run had already ended waited all of StopGrace, and the job stayed
// "going back to the queue: Takt is stopping it" for those 10 seconds.
func TestStartBackgroundReapsWhatItStartsItself(t *testing.T) {
	oldBus := backgroundBus
	t.Cleanup(func() { backgroundBus = oldBus })
	backgroundBus = func() string { return "" }
	pid, err := startBackground(background{unit: "takt-runner-x"}, "/bin/true")
	if err != nil || pid <= 0 {
		t.Fatalf("start: pid %d, %v", pid, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still answers 5s after it ended: never reaped", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
