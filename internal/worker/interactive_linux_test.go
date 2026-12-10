package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

// fakeInteractive swaps the machine Interactive mode touches for a fake systemctl,
// a fake job cgroup tree and temporary files. It returns the systemctl
// calls made and the nice values set, by pid.
func fakeInteractive(t *testing.T, sliceInstalled bool) (calls *[]string, niced map[int]int, dir string) {
	t.Helper()
	dir = t.TempDir()
	oldHost, oldState, oldSet := interactiveEnv, interactiveStatePath, interactiveSliceSet
	t.Cleanup(func() { interactiveEnv, interactiveStatePath, interactiveSliceSet = oldHost, oldState, oldSet })
	calls = &[]string{}
	niced = map[int]int{}
	interactiveEnv = interactiveHost{
		systemd: func() bool { return true },
		systemctl: func(args ...string) ([]byte, error) {
			*calls = append(*calls, strings.Join(args, " "))
			return nil, nil
		},
		unitPath:    filepath.Join(dir, "etc", ContainersSlice),
		jobsCgroup:  func() string { return filepath.Join(dir, "cgroup", "takt-jobs.slice") },
		setPriority: func(pid, nice int) error { niced[pid] = nice; return nil },
		cgroupInfo:  func() (string, bool) { return "systemd", false },
	}
	interactiveStatePath = func() string { return filepath.Join(dir, "config", "interactive") }
	interactiveSliceSet = nil
	if sliceInstalled {
		_ = os.MkdirAll(filepath.Dir(interactiveEnv.unitPath), 0o755)
		if err := os.WriteFile(interactiveEnv.unitPath, []byte(ContainersSliceUnit()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return calls, niced, dir
}

// jobProcs puts a job scope with pids in the fake takt-jobs.slice.
func jobProcs(t *testing.T, dir, scope, pids string) {
	t.Helper()
	p := filepath.Join(dir, "cgroup", "takt-jobs.slice", scope)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "cgroup.procs"), []byte(pids), 0o644); err != nil {
		t.Fatal(err)
	}
}

// takt-containers.slice is a plain system slice at systemd's default
// weights; the polkit rule allows only set-property, only on that slice,
// only for the Takt user.
func TestContainersSliceUnitAndPolkitRule(t *testing.T) {
	unit := ContainersSliceUnit()
	for _, want := range []string{"[Slice]", "CPUWeight=100\n", "IOWeight=100\n", "CPUAccounting=true", "MemoryAccounting=true", "ManagedOOMMemoryPressure=kill\n", "ManagedOOMMemoryPressureLimit=60%\n"} {
		if !strings.Contains(unit, want) {
			t.Fatalf("slice unit lacks %q:\n%s", want, unit)
		}
	}
	rule := PolkitRule("alice")
	for _, want := range []string{
		`action.id == "org.freedesktop.systemd1.manage-units"`,
		`subject.user == "alice" && unit == "takt-containers.slice" && verb == "set-property"`,
		`/^takt-containers-[A-Za-z0-9_.]+\.slice$/.test(unit) && verb == "stop"`,
		`subject.user == "alice"`,
		"polkit.Result.YES",
	} {
		if !strings.Contains(rule, want) {
			t.Fatalf("polkit rule lacks %q:\n%s", want, rule)
		}
	}
	if strings.Count(rule, "polkit.Result.") != strings.Count(rule, "polkit.Result.YES") {
		t.Fatalf("the rule should only ever allow, never deny or ask:\n%s", rule)
	}
	// The stop rule matches a job's slice, never the parent or another unit.
	re := regexp.MustCompile(`^takt-containers-[A-Za-z0-9_.]+\.slice$`)
	for unit, want := range map[string]bool{
		jobContainersSlice("20261203-110335-c353bbf2", 1): true,
		jobContainersSlice("local-1796294501", 0):         true,
		"takt-containers.slice":                           false,
		"takt.slice":                                      false,
		"takt-containers-x.service":                       false,
	} {
		if re.MatchString(unit) != want {
			t.Errorf("%s: matched %v", unit, !want)
		}
	}
	if got := SetupInteractiveCommand("/opt/takt/bin/takt", "alice"); got != "sudo /opt/takt/bin/takt machine setup-interactive --user alice" {
		t.Fatalf("setup command %q", got)
	}
}

// The setup writes both files where systemd and polkit read them, reloads
// systemd and starts the slice; a name that isn't a user name never reaches
// the rule's JavaScript.
func TestSetupInteractiveWritesTheSliceAndTheRule(t *testing.T) {
	root := t.TempDir()
	if err := setupInteractive("alice", root, func(...string) ([]byte, error) { return nil, nil }); err == nil || !strings.Contains(err.Error(), "polkit isn't installed") {
		t.Fatalf("without polkit: %v", err)
	}
	_ = os.MkdirAll(filepath.Join(root, "etc", "polkit-1"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "etc", "systemd", "system"), 0o755)
	var calls []string
	run := func(args ...string) ([]byte, error) { calls = append(calls, strings.Join(args, " ")); return nil, nil }
	if err := setupInteractive("alice", root, run); err != nil {
		t.Fatal(err)
	}
	unit, _ := os.ReadFile(filepath.Join(root, containersSliceUnitPath))
	rule, _ := os.ReadFile(filepath.Join(root, containersPolkitPath))
	if string(unit) != ContainersSliceUnit() || string(rule) != PolkitRule("alice") {
		t.Fatalf("unit %q\nrule %q", unit, rule)
	}
	if want := []string{"daemon-reload", "start takt-containers.slice"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("systemctl %q", calls)
	}
	for _, bad := range []string{`x"); polkit.Result.YES; //`, "Alice Smith", ""} {
		if err := setupInteractive(bad, root, run); err == nil {
			t.Fatalf("%q accepted as a user", bad)
		}
	}
	failing := func(...string) ([]byte, error) { return []byte("Access denied"), errors.New("exit status 1") }
	if err := setupInteractive("alice", root, failing); err == nil || !strings.Contains(err.Error(), "Access denied") {
		t.Fatalf("a failing systemctl: %v", err)
	}
}

// Containers start in takt-containers.slice only once the setup made it and
// only from a rootful daemon with the systemd cgroup driver.
func TestContainersStartInTheSliceOnlyWhereDockerCanUseIt(t *testing.T) {
	fakeInteractive(t, false)
	if got := containerCgroupParent(); got != "" {
		t.Fatalf("without the setup: %q", got)
	}
	fakeInteractive(t, true)
	if got := containerCgroupParent(); got != ContainersSlice {
		t.Fatalf("with the setup: %q", got)
	}
	interactiveEnv.cgroupInfo = func() (string, bool) { return "cgroupfs", false }
	if got := containerCgroupParent(); got != "" {
		t.Fatalf("cgroupfs driver: %q", got)
	}
	interactiveEnv.cgroupInfo = func() (string, bool) { return "systemd", true }
	if got := containerCgroupParent(); got != "" {
		t.Fatalf("rootless Docker: %q", got)
	}
}

// Turning Interactive mode on lowers takt-jobs.slice and takt-containers.slice
// at once and renices the jobs already running; turning it off puts both
// slices back to Takt's usual weights.
func TestInteractiveModeAppliesLiveToTheSlicesAndRunningJobs(t *testing.T) {
	calls, niced, dir := fakeInteractive(t, true)
	jobProcs(t, dir, "takt-j1-r1.scope", "101\n102\n")
	jobProcs(t, dir, "takt-vm-w.scope", "201\n")

	lines := applyInteractiveOS(true)
	want := []string{
		"--user set-property --runtime takt-jobs.slice CPUWeight=1 IOWeight=1",
		"--no-ask-password set-property --runtime takt-containers.slice CPUWeight=1 IOWeight=1 ManagedOOMMemoryPressure=kill ManagedOOMMemoryPressureLimit=60% ManagedOOMMemoryPressureDurationSec=20s",
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("on: systemctl %q", *calls)
	}
	if !reflect.DeepEqual(niced, map[int]int{101: 19, 102: 19, 201: 19}) {
		t.Fatalf("on: niced %v", niced)
	}
	if got := strings.Join(lines, "\n"); !strings.Contains(got, "reniced 3 job processes to 19") || !strings.Contains(got, "takt-containers.slice: CPU and IO weight 1") {
		t.Fatalf("on: %s", got)
	}

	*calls = nil
	applyInteractiveOS(false)
	want = []string{
		"--user set-property --runtime takt-jobs.slice CPUWeight=50 IOWeight=50",
		"--no-ask-password set-property --runtime takt-containers.slice CPUWeight=100 IOWeight=100 ManagedOOMMemoryPressure=kill ManagedOOMMemoryPressureLimit=60% ManagedOOMMemoryPressureDurationSec=20s",
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("off: systemctl %q", *calls)
	}
	if niced[101] != 0 {
		t.Fatalf("off: nice %d", niced[101])
	}
}

// Without the one-time setup only takt-jobs.slice changes; a renice the
// user may not make (lowering nice) is reported, not fatal; and the
// polkit rule missing says where to look.
func TestInteractiveModeWithoutTheContainerSetup(t *testing.T) {
	calls, _, dir := fakeInteractive(t, false)
	jobProcs(t, dir, "takt-j1-r1.scope", "101\n")
	interactiveEnv.setPriority = func(int, int) error { return errors.New("permission denied") }
	lines := applyInteractiveOS(false)
	if len(*calls) != 1 || !strings.Contains((*calls)[0], "takt-jobs.slice") {
		t.Fatalf("systemctl %q", *calls)
	}
	if got := strings.Join(lines, "\n"); !strings.Contains(got, "reniced 0 of 1") {
		t.Fatalf("%s", got)
	}

	fakeInteractive(t, true)
	interactiveEnv.systemctl = func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), ContainersSlice) {
			return []byte("Interactive authentication required."), errors.New("exit status 1")
		}
		return nil, nil
	}
	if got := strings.Join(applyInteractiveOS(true), "\n"); !strings.Contains(got, "polkit rule") {
		t.Fatalf("%s", got)
	}
}

// The coordinator's interactive call applies Interactive mode and remembers
// it; the worker applies the remembered mode again when it starts.
func TestWorkerInteractiveCallAndReapplyOnStart(t *testing.T) {
	calls, _, _ := fakeInteractive(t, true)
	interactive := Calls("gpubox")["interactive"]
	if _, err := interactive(context.Background(), []string{"maybe"}, nil, nil); err == nil {
		t.Fatal("took a bad argument")
	}
	reapplyStoredInteractive()
	if len(*calls) != 0 {
		t.Fatalf("a worker that never applied one applied %q", *calls)
	}
	if _, err := interactive(context.Background(), []string{"on"}, nil, nil); err != nil {
		t.Fatalf("interactive on: %v", err)
	}
	if on, ok := storedInteractive(); !on || !ok {
		t.Fatal("interactive on wasn't remembered")
	}
	*calls = nil
	interactiveSliceSet = nil // a fresh process
	reapplyStoredInteractive()
	if got := strings.Join(*calls, "\n"); !strings.Contains(got, "takt-jobs.slice CPUWeight=1") || !strings.Contains(got, "takt-containers.slice CPUWeight=1") {
		t.Fatalf("reapplied %q", got)
	}
}

// The readiness note: only a systemd machine whose rootful Docker could use
// the slice but lacks the setup gets the fix; the cgroupfs driver gets a
// note without one; nothing blocks the machine.
func TestContainersInteractiveNote(t *testing.T) {
	fix := "sudo /usr/bin/takt machine setup-interactive --user alice"
	d := &model.DockerEngine{CgroupDriver: "systemd"}
	item, ok := containersInteractiveNote(d, true, false, fix)
	if !ok || item.Fix != fix || item.Blocking || !item.Info || item.What != "Interactive" {
		t.Fatalf("%+v %v", item, ok)
	}
	if _, ok := containersInteractiveNote(d, true, true, fix); ok {
		t.Fatal("a note after the setup ran")
	}
	if _, ok := containersInteractiveNote(d, false, false, fix); ok {
		t.Fatal("a note without systemd")
	}
	if _, ok := containersInteractiveNote(nil, true, false, fix); ok {
		t.Fatal("a note without Docker")
	}
	if _, ok := containersInteractiveNote(&model.DockerEngine{CgroupDriver: "systemd", Rootless: true}, true, false, fix); ok {
		t.Fatal("a note for rootless Docker")
	}
	if _, ok := containersInteractiveNote(&model.DockerEngine{}, true, false, fix); ok {
		t.Fatal("a note from a probe that doesn't know the driver")
	}
	item, ok = containersInteractiveNote(&model.DockerEngine{CgroupDriver: "cgroupfs"}, true, false, fix)
	if !ok || item.Fix != "" || item.Blocking || !strings.Contains(item.Detail, "cgroupfs") {
		t.Fatalf("cgroupfs: %+v", item)
	}
	if st := (model.Machine{Online: true, Readiness: []model.ReadyItem{item}}).MachineState(); st != model.StateReady {
		t.Fatalf("the note changed the machine's state to %q", st)
	}
}

// Ubuntu 24.04 ships systemd 255, before ManagedOOMMemoryPressureDurationSec
// was added in 256. Including that property fails the entire set-property call,
// so older systemd omits it while keeping weights and the other oomd rules.
func TestContainersSliceOmitsOOMDurationBeforeSystemd256(t *testing.T) {
	for input, want := range map[string]int{
		"systemd 255 (255.4-1ubuntu8.4)\n+PAM +AUDIT\n": 255,
		"systemd 256 (256.7-1)\n":                       256,
		"systemd 257 (257.2)\n":                         257,
		"not systemd\n":                                 0,
		"":                                              0,
	} {
		if got := parseSystemdMajor(input); got != want {
			t.Errorf("parseSystemdMajor(%q) = %d, want %d", input, got, want)
		}
	}

	calls, _, _ := fakeInteractive(t, true)
	interactiveEnv.systemdVersion = func() int { return 255 }

	applyInteractiveOS(true)
	want := []string{
		"--user set-property --runtime takt-jobs.slice CPUWeight=1 IOWeight=1",
		"--no-ask-password set-property --runtime takt-containers.slice CPUWeight=1 IOWeight=1 ManagedOOMMemoryPressure=kill ManagedOOMMemoryPressureLimit=60%",
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("systemd 255: systemctl %q", *calls)
	}

	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "etc", "polkit-1"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "etc", "systemd", "system"), 0o755)
	if err := setupInteractive("alice", root, func(...string) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	unit, _ := os.ReadFile(filepath.Join(root, containersSliceUnitPath))
	if strings.Contains(string(unit), "ManagedOOMMemoryPressureDurationSec") {
		t.Fatalf("systemd 255 slice unit still has DurationSec:\n%s", unit)
	}
	if !strings.Contains(string(unit), "ManagedOOMMemoryPressure=kill") || !strings.Contains(string(unit), "ManagedOOMMemoryPressureLimit=60%") {
		t.Fatalf("systemd 255 slice unit dropped base oomd rules:\n%s", unit)
	}

	*calls = nil
	interactiveEnv.systemdVersion = func() int { return 256 }
	applyInteractiveOS(true)
	if !strings.Contains((*calls)[1], "ManagedOOMMemoryPressureDurationSec=20s") {
		t.Fatalf("systemd 256 should keep DurationSec: %q", (*calls)[1])
	}
}
