package launchd

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fake answers bootout with booted and refuses the first refusals bootstraps.
func fake(t *testing.T, loaded bool, refusals int) *[]string {
	t.Helper()
	var calls []string
	oldRun, oldPause := run, pause
	t.Cleanup(func() { run, pause = oldRun, oldPause })
	pause = func(time.Duration) {}
	run = func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "bootout":
			if loaded {
				return nil, nil
			}
			return []byte("Boot-out failed: 3: No such process\n"), errors.New("exit status 3")
		case "bootstrap":
			if refusals != 0 {
				refusals--
				return []byte("Bootstrap failed: 5: Input/output error\n"), errors.New("exit status 5")
			}
		}
		return nil, nil
	}
	return &calls
}

// Setting a Mac up again unloads its running worker, and bootstrap refuses
// until launchd has finished with it: Reload waits that out instead of
// leaving the worker stopped until the next login.
func TestReloadWaitsForTheOldJobToGo(t *testing.T) {
	calls := fake(t, true, 3)
	if err := Reload("gui/501", "now.takt.worker", "/p.plist"); err != nil {
		t.Fatal(err)
	}
	want := []string{"bootout gui/501/now.takt.worker", "bootstrap gui/501 /p.plist", "bootstrap gui/501 /p.plist", "bootstrap gui/501 /p.plist", "bootstrap gui/501 /p.plist"}
	if strings.Join(*calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(*calls, "\n"))
	}
}

func TestReloadGivesUpWithLaunchctlsWords(t *testing.T) {
	calls := fake(t, true, -1)
	err := Reload("gui/501", "now.takt.worker", "/p.plist")
	if err == nil || err.Error() != "Bootstrap failed: 5: Input/output error" {
		t.Fatalf("err = %v", err)
	}
	if len(*calls) != 1+Tries {
		t.Fatalf("%d calls, want %d", len(*calls), 1+Tries)
	}
}

// With nothing to unload, a refusal means no GUI session: it says so at
// once rather than retrying for ten seconds.
func TestReloadTriesOnceWhenNothingWasLoaded(t *testing.T) {
	calls := fake(t, false, -1)
	if err := Reload("gui/501", "now.takt.coordinator", "/p.plist"); err == nil {
		t.Fatal("no error")
	}
	if len(*calls) != 2 {
		t.Fatalf("calls: %v", *calls)
	}
}

func TestReloadFirstStart(t *testing.T) {
	calls := fake(t, false, 0)
	if err := Reload("gui/501", "now.takt.coordinator", "/p.plist"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls: %v", *calls)
	}
}
