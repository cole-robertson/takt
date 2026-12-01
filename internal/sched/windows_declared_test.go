package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A project that declares what its Windows jobs need (takt.yml windows)
// gets them run in VMs from its own image, reproducibly: never on a Windows
// machine that happens to have its tools, unless the job asks for
// windows-native, which runs only there.
func TestDeclaredWindowsJobsRunOnlyInVMs(t *testing.T) {
	now := time.Now()
	host := winHost("workstation", "windows", "windows-vm", model.WindowsSetupFeature)
	win := nativeWindows("laptop-windows")
	job := model.Job{ID: "w", State: model.StateQueued, CreatedAt: now, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}},
		SnapshotRef: "refs/takt/snap-1", WorkDir: "/w", WindowsSetup: "winget install ruby"}

	if MachineFitsStatic(win, job, job.Needs, now) {
		t.Fatal("a declared project's job placed on a Windows machine")
	}
	if why := ExplainRefusal(win, MachineUsage{}, job, job.Needs, now); !strings.Contains(why, "run in VMs from its own Windows image") {
		t.Fatalf("%q", why)
	}
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{host, win}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "workstation" {
		t.Fatalf("not in a VM: %+v", acts)
	}
	// A host whose worker predates this way of building project images
	// would boot the bare base image: it takes the project's jobs once it
	// updates, and other Windows jobs meanwhile.
	older := winHost("flow", "windows", "windows-vm")
	if MachineFitsStatic(older, job, job.Needs, now) {
		t.Fatal("a declared job placed on a host with an older worker")
	}
	if why := ExplainRefusal(older, MachineUsage{}, job, job.Needs, now); !strings.Contains(why, "worker is older") {
		t.Fatalf("%q", why)
	}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{older, host}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Machine != "workstation" {
		t.Fatalf("%+v", acts)
	}
	plain := job
	plain.WindowsSetup = ""
	if !MachineFitsStatic(older, plain, plain.Needs, now) {
		t.Fatal("an undeclared Windows job refused by an older host")
	}
	envOnly := job
	envOnly.WindowsSetup, envOnly.WindowsEnv = "", []string{`VCPKG_INSTALLATION_ROOT=C:\vcpkg`}
	if MachineFitsStatic(win, envOnly, envOnly.Needs, now) {
		t.Fatal("windows.env alone is a declaration too")
	}

	// windows-native: only a Windows machine, whatever the project declares.
	native := job
	native.Needs.Features = []string{"windows-native"}
	if !IsWindowsVMJob(native) || !MachineFitsStatic(win, native, native.Needs, now) {
		t.Fatalf("windows-native refused by the Windows machine: %s", ExplainRefusal(win, MachineUsage{}, native, native.Needs, now))
	}
	if MachineFitsStatic(host, native, native.Needs, now) {
		t.Fatal("windows-native placed in a VM")
	}
	if why := ExplainRefusal(host, MachineUsage{}, native, native.Needs, now); !strings.Contains(why, "asks for windows-native") {
		t.Fatalf("%q", why)
	}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{host, win}, Queued: []model.Job{native}})
	if len(acts) != 1 || acts[0].Machine != "laptop-windows" {
		t.Fatalf("%+v", acts)
	}
	both := native
	both.Needs.Features = []string{"windows", "windows-native"}
	if !MachineFitsStatic(win, both, both.Needs, now) || MachineFitsStatic(host, both, both.Needs, now) {
		t.Fatal("windows plus windows-native")
	}

	// Waiting: a declared project's job has no VM host to go to, even with
	// a Windows machine there; a windows-native job has no Windows machine.
	off := host
	off.WindowsVMs = nil
	off.Features = []string{"linux", "amd64", "kvm"}
	why, ok := WindowsWait([]model.Machine{off, win}, job, job.Needs.Features)
	if !ok || !strings.HasPrefix(why, WindowsVMsOff) || !strings.Contains(why, "windows-native") {
		t.Fatalf("%q", why)
	}
	if _, ok := WindowsWait([]model.Machine{off, win}, model.Job{}, job.Needs.Features); ok {
		t.Fatal("an undeclared job waits for the Windows machine the usual way")
	}
	if why, ok := WindowsWait([]model.Machine{host}, native, native.Needs.Features); !ok || !strings.Contains(why, "no Windows machine joined") {
		t.Fatalf("%q", why)
	}
	if _, ok := WindowsWait([]model.Machine{host, win}, native, native.Needs.Features); ok {
		t.Fatal("waits though a Windows machine joined")
	}
}
