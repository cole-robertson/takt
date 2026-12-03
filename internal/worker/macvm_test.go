//go:build !windows

package worker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeTart puts a tart on the test's PATH whose VMs answer only from the
// clone numbered bootsOn (0: never), and returns the file it logs to.
func fakeTart(t *testing.T, bootsOn int) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("TAKT_CACHE_DIR", filepath.Join(home, "cache"))
	state := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
state='` + state + `'
echo "$*" >> "$state/log"
case "$1" in
clone) n=$(cat "$state/clones" 2>/dev/null || echo 0); echo $((n+1)) > "$state/clones" ;;
run) exec sleep 30 ;;
exec)
  if [ "$2" = "-i" ]; then cat >/dev/null; echo "job ran"; exit 0; fi
  n=$(cat "$state/clones" 2>/dev/null || echo 0)
  if [ ` + "\"$n\"" + ` = "` + itoa(bootsOn) + `" ]; then exit 0; fi
  echo "Error: the specified VM \"$2\" does not exist" >&2; exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tart"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	oldLimit, oldPoll := macVMBootLimit, macVMBootPoll
	macVMBootLimit, macVMBootPoll = 300*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { macVMBootLimit, macVMBootPoll = oldLimit, oldPoll })
	return filepath.Join(state, "log")
}

func itoa(n int) string {
	if n == 0 {
		return "never"
	}
	return string(rune('0' + n))
}

// A macOS VM that never booted lost three checks that passed on a rerun:
// Takt tries once more on a fresh VM, says so, and runs the job there.
func TestAMacVMThatDoesntBootIsReplacedOnce(t *testing.T) {
	log := fakeTart(t, 2)
	var out bytes.Buffer
	res := runInMacVM(context.Background(), ExecRequest{JobID: "mac-boot", Command: "swift test", WorkDir: t.TempDir()}, t.TempDir(), &out)
	if res.ExitCode != 0 || res.InfraError != "" {
		t.Fatalf("result %+v: %s", res, out.String())
	}
	if !strings.Contains(out.String(), "takt: the macOS VM didn't come up (it didn't boot within 300ms") ||
		!strings.Contains(out.String(), "trying once more on a fresh VM") || !strings.Contains(out.String(), "job ran") {
		t.Fatalf("log %q", out.String())
	}
	calls, _ := os.ReadFile(log)
	if n := strings.Count(string(calls), "clone "); n != 2 {
		t.Fatalf("%d clones: %s", n, calls)
	}
	if n := strings.Count(string(calls), "delete takt-mac-boot-r0"); n < 3 {
		t.Fatalf("the VMs weren't deleted: %s", calls)
	}
}

// Twice is enough: a second VM that doesn't boot loses the job, saying so.
func TestAMacVMThatNeverBootsLosesTheJobAfterOneRetry(t *testing.T) {
	log := fakeTart(t, 0)
	var out bytes.Buffer
	res := runInMacVM(context.Background(), ExecRequest{JobID: "mac-boot", Command: "swift test", WorkDir: t.TempDir()}, t.TempDir(), &out)
	if res.ExitCode != 1 || !strings.HasPrefix(res.InfraError, "macOS VM: it didn't boot within 300ms") || !strings.HasSuffix(res.InfraError, "on a fresh VM too") {
		t.Fatalf("result %+v", res)
	}
	if calls, _ := os.ReadFile(log); strings.Count(string(calls), "clone ") != 2 {
		t.Fatalf("calls %s", calls)
	}
}
