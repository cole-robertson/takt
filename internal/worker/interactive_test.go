//go:build linux

package worker

import (
	"bytes"
	"context"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/systemdrun"
)

// A job in place runs in a scope whose weight follows its cores and
// priority, Interactive mode or not: Interactive mode lowers takt-jobs.slice, live,
// so turning it off reaches the jobs that started in it. A job started in
// Interactive mode also runs at nice 19.
func TestScopeArgsLeaveInteractiveModeToTheJobsSlice(t *testing.T) {
	old, oldHelp := systemdVersion, systemdrun.Help
	systemdVersion = func() int { return 252 }
	systemdrun.Help = func() string { return "" }
	systemdrun.Forget()
	defer func() { systemdVersion, systemdrun.Help = old, oldHelp; systemdrun.Forget() }()
	req := ExecRequest{JobID: "j", Command: "make test", Cores: 4, MemMB: 2048, Priority: model.PriorityCheck}
	got := scopeArgs(req, "takt-j-r1")
	want := []string{"--user", "--scope", "--quiet", "--collect", "--slice=takt-jobs.slice", "--unit=takt-j-r1",
		"-p", "CPUWeight=400", "-p", "TimeoutStopSec=10s", "-p", "MemoryMax=2048M", "-p", "MemorySwapMax=0", "--", "sh", "-c", "make test"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plain scope %q", got)
	}

	req.Interactive = true
	got = scopeArgs(req, "takt-j-r1")
	want = []string{"--user", "--scope", "--quiet", "--collect", "--slice=takt-jobs.slice", "--unit=takt-j-r1",
		"-p", "CPUWeight=400", "-p", "TimeoutStopSec=10s", "-p", "MemoryMax=2048M", "-p", "MemorySwapMax=0",
		"--", "nice", "-n", "19", "sh", "-c", "make test"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Interactive scope %q", got)
	}
}

// At its cap the kernel kills the whole scope at once, where systemd can
// say so (253 on; Exec sets memory.oom.group itself on older ones).
func TestScopeArgsKillTheWholeScopeAtItsCap(t *testing.T) {
	old := systemdVersion
	systemdVersion = func() int { return 262 }
	defer func() { systemdVersion = old }()
	got := strings.Join(scopeArgs(ExecRequest{JobID: "j", Command: "make test", Cores: 4, MemMB: 2048}, "takt-j-r1"), " ")
	if !strings.Contains(got, "-p MemorySwapMax=0 -p OOMPolicy=kill --") {
		t.Fatalf("scope %q", got)
	}
	if got := strings.Join(scopeArgs(ExecRequest{JobID: "j", Command: "make test", Cores: 4}, "takt-j-r1"), " "); strings.Contains(got, "OOMPolicy") {
		t.Fatalf("uncapped scope %q", got)
	}
	if v := systemdrun.ParseVersion("systemd 262 (262.2-1-arch)\n+PAM +AUDIT\n"); v != 262 {
		t.Fatalf("version %d", v)
	}
	if v := systemdrun.ParseVersion("bash: systemd-run: not found"); v != 0 {
		t.Fatalf("version %d", v)
	}
}

// systemd-run passes a scope's words on as written where it is told
// --expand-environment=no (254 on), and as they are before that: the job's
// shell gets every "$" of its command, never "$$".
func TestScopeArgsKeepDollarsForTheShell(t *testing.T) {
	oldV, oldHelp := systemdVersion, systemdrun.Help
	defer func() { systemdVersion, systemdrun.Help = oldV, oldHelp; systemdrun.Forget() }()
	req := ExecRequest{JobID: "j", Command: `echo ${#x} $1 $$ $HOME`, Cores: 1, Priority: model.PriorityCheck}
	for _, tc := range []struct {
		version int
		help    string
		want    string
	}{
		{246, "systemd-run [OPTIONS...]\n", "--unit=takt-j-r1 -p CPUWeight=100 -- sh -c echo ${#x} $1 $$ $HOME"},
		{257, "     --expand-environment=BOOL    Control expansion\n", "--unit=takt-j-r1 -p CPUWeight=100 -p TimeoutStopSec=10s --expand-environment=no -- sh -c echo ${#x} $1 $$ $HOME"},
		{262, "     --expand-environment=BOOL    Control expansion\n", "--unit=takt-j-r1 -p CPUWeight=100 -p TimeoutStopSec=10s --expand-environment=no -- sh -c echo ${#x} $1 $$ $HOME"},
	} {
		systemdVersion = func() int { return tc.version }
		systemdrun.Help = func() string { return tc.help }
		systemdrun.Forget()
		if got := strings.Join(scopeArgs(req, "takt-j-r1"), " "); !strings.HasSuffix(got, tc.want) {
			t.Fatalf("%d: %q", tc.version, got)
		}
	}
}

func TestExecPassesDollarsToTheShellUnderSystemd(t *testing.T) {
	if !hasSystemdUser() {
		t.Skip("jobs run in scopes only under systemd")
	}
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "dollar-test", WorkDir: t.TempDir(), MemMB: 256,
		Command: `set -- one; x=abcd; echo "len=${#x} first=$1 pid=$$ home=$HOME"`}, &out)
	if res.ExitCode != 0 {
		t.Fatalf("got %+v: %s", res, out.String())
	}
	home, _ := os.UserHomeDir()
	if !regexp.MustCompile(`len=4 first=one pid=[0-9]+ home=` + regexp.QuoteMeta(home) + `\n`).MatchString(out.String()) {
		t.Fatalf("the shell didn't get the command as written: %q", out.String())
	}
}

// Without takt-containers.slice a container sits under system.slice, where
// only its own weight can do anything: in Interactive mode, Docker's lowest. In
// the slice its weight follows its cores and priority, Interactive mode or not,
// since Interactive mode lowers the slice.
func TestContainerPriorityInInteractiveModeIsDockersLowest(t *testing.T) {
	req := ExecRequest{Cores: 4, Priority: model.PriorityCheck}
	if got := strings.Join(containerPriorityArgs(req, ""), " "); got != "--cpu-shares 4096" {
		t.Fatalf("plain container %q", got)
	}
	req.Priority = model.PriorityExplore
	if got := strings.Join(containerPriorityArgs(req, ""), " "); got != "--cpu-shares 256" {
		t.Fatalf("P2 container %q", got)
	}
	req.Interactive = true
	if got := strings.Join(containerPriorityArgs(req, ""), " "); got != "--cpu-shares 2 --blkio-weight 10" {
		t.Fatalf("Interactive container %q", got)
	}
	req.Priority = model.PriorityCheck
	if got := strings.Join(containerPriorityArgs(req, ContainersSlice), " "); got != "--cpu-shares 4096 --cgroup-parent=takt-containers.slice" {
		t.Fatalf("Interactive container in the slice %q", got)
	}
	req.Interactive = false
	if got := strings.Join(containerPriorityArgs(req, ContainersSlice), " "); got != "--cpu-shares 4096 --cgroup-parent=takt-containers.slice" {
		t.Fatalf("container in the slice %q", got)
	}
}

// A Windows VM's scope keeps systemd's default weights: takt-jobs.slice
// carries Interactive mode, so turning it off reaches a VM already running.
func TestWindowsVMScopeLeavesInteractiveModeToTheSlice(t *testing.T) {
	got := strings.Join(vmScopeArgs("takt-vm-x.scope", 42, 5120), " ")
	if !strings.Contains(got, "takt-vm-x.scope fail 4 ") || strings.Contains(got, "Weight") {
		t.Fatalf("%q", got)
	}
}

func TestPmsetSaysWhetherAMacHasABattery(t *testing.T) {
	book := "Now drawing from 'Battery Power'\n -InternalBattery-0 (id=1234)\t87%; discharging; 5:12 remaining present: true\n"
	mini := "Now drawing from 'AC Power'\n"
	if !pmsetHasBattery(book) || pmsetHasBattery(mini) {
		t.Fatal("pmset battery detection is wrong")
	}
}

// Interactive mode lowers takt-jobs.slice itself: a scope's weight counts only
// against the other jobs, the slice's against the person's programs.
func TestInteractiveModeLowersTheJobsSlice(t *testing.T) {
	if got := strings.Join(interactiveSliceArgs(jobsSliceInteractiveWeight), " "); got != "--user set-property --runtime takt-jobs.slice CPUWeight=1 IOWeight=1" {
		t.Fatalf("%q", got)
	}
	if got := strings.Join(interactiveSliceArgs(jobsSliceWeight), " "); got != "--user set-property --runtime takt-jobs.slice CPUWeight=50 IOWeight=50" {
		t.Fatalf("%q", got)
	}
}
