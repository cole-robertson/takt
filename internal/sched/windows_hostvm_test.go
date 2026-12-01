package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// windowsVMHost is a Windows machine with Windows VMs on and its image
// ready: it advertises windows-vm beside its native windows.
func windowsVMHost(name string) model.Machine {
	m := nativeWindows(name)
	on := true
	m.WindowsVMs = &on
	m.WindowsVMHost = &model.HostCheck{}
	m.Features = append(m.Features, "windows-vm", model.WindowsSetupFeature)
	return m
}

// A Windows machine with Windows VMs on runs a declared project's Windows
// jobs (takt.yml windows) and jobs asking for windows-vm in fresh VMs, and
// other Windows jobs natively, as before. Its VMs count against it and the
// VM limit like a KVM host's.
func TestAWindowsHostRunsDeclaredJobsInVMs(t *testing.T) {
	now := time.Now()
	laptop := windowsVMHost("laptop")
	plain := model.Job{ID: "p", State: model.StateQueued, CreatedAt: now, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}},
		SnapshotRef: "refs/takt/snap-1", WorkDir: "/w"}
	declared := plain
	declared.ID, declared.WindowsSetup = "d", "winget install ruby"
	vmAsk := plain
	vmAsk.ID, vmAsk.Needs.Features = "v", []string{"windows-vm"}
	native := declared
	native.ID, native.Needs.Features = "n", []string{"windows-native"}

	if InWindowsVM(laptop, plain) || InWindowsVM(laptop, native) {
		t.Fatal("an undeclared or windows-native job in a VM on a Windows machine")
	}
	if !InWindowsVM(laptop, declared) || !InWindowsVM(laptop, vmAsk) {
		t.Fatal("a declared or windows-vm job not in a VM on a Windows machine with Windows VMs")
	}
	for _, j := range []model.Job{plain, declared, vmAsk, native} {
		if !MachineFitsStatic(laptop, j, j.Needs, now) {
			t.Fatalf("%s refused: %s", j.ID, Refuse(laptop, Usage{}, j, j.Needs, now).String())
		}
	}
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{laptop}, Queued: []model.Job{declared}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "laptop" {
		t.Fatalf("%+v", acts)
	}

	// A VM's worker gets its checkout from the coordinator: no Git for
	// Windows needed on the host, which native jobs still need.
	noGit := laptop
	noGit.Features = []string{"windows", "amd64", "powershell", "windows-vm", model.WindowsSetupFeature}
	if !MachineFitsStatic(noGit, declared, declared.Needs, now) {
		t.Fatalf("a VM job needs the host's Git: %s", Refuse(noGit, Usage{}, declared, declared.Needs, now).String())
	}
	if MachineFitsStatic(noGit, plain, plain.Needs, now) {
		t.Fatal("a native job placed without Git for Windows")
	}

	// Without Windows VMs, a declared project's jobs go elsewhere, saying why.
	off := nativeWindows("laptop")
	if MachineFitsStatic(off, declared, declared.Needs, now) {
		t.Fatal("a declared job placed on a Windows machine without Windows VMs")
	}
	if why := Refuse(off, Usage{}, declared, declared.Needs, now).String(); !strings.Contains(why, "Windows VMs are off") {
		t.Fatalf("%q", why)
	}

	// Two VMs at most, as on a KVM host; native jobs aren't held to it.
	full := Usage{Jobs: 2, WinJobs: 2, Cores: 4, MemMB: 8192}
	if MachineFitsNow(laptop, full, declared, declared.Needs, now) {
		t.Fatal("a third Windows VM started on a Windows machine")
	}
	if !MachineFitsNow(laptop, full, plain, plain.Needs, now) {
		t.Fatal("a native job held to the VM limit")
	}
	running := []model.Job{
		{ID: "r1", State: model.StateRunning, Machine: "laptop", Needs: declared.Needs, SnapshotRef: "x", WorkDir: "/w", WindowsSetup: "x"},
		{ID: "r2", State: model.StateRunning, Machine: "laptop", Needs: declared.Needs, SnapshotRef: "x", WorkDir: "/w", WindowsSetup: "x"},
	}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{laptop}, Running: running, Queued: []model.Job{declared}})
	for _, a := range acts {
		if a.Kind == ActionStart {
			t.Fatalf("a third VM: %+v", acts)
		}
	}

	// A KVM host and the Windows machine: a declared job may go to either
	// (no preference for the Windows machine, where it boots a VM too); an
	// undeclared one still prefers the Windows machine.
	host := winHost("workstation", "windows", "windows-vm", model.WindowsSetupFeature)
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{host, laptop}, Queued: []model.Job{plain}})
	if len(acts) != 1 || acts[0].Machine != "laptop" {
		t.Fatalf("%+v", acts)
	}
	if _, ok := WindowsWait([]model.Machine{laptop}, declared, declared.Needs.Features); ok {
		t.Fatal("waits though the Windows machine runs VMs")
	}
}

// A Windows host that can't build the image, with none to pull, says so
// in why a Windows VM job waits.
func TestWindowsWaitNamesAHostWaitingForTheImage(t *testing.T) {
	laptop := nativeWindows("laptop")
	on := true
	laptop.WindowsVMs = &on
	laptop.Readiness = []model.ReadyItem{{What: "Windows image", Detail: WaitingForImage + "no Linux host with KVM and Windows VMs on has built it yet"}}
	job := model.Job{Needs: model.Needs{Features: []string{"windows"}}, WindowsSetup: "x", SnapshotRef: "s"}
	why, ok := WindowsWait([]model.Machine{laptop}, job, job.Needs.Features)
	if !ok || why != "needs windows: laptop is waiting for the Windows image: no Linux host with KVM and Windows VMs on has built it yet" {
		t.Fatalf("%q", why)
	}
}

// A host with Windows VMs on whose image isn't ready says why, and when it
// tries again, to a job that waits for it, rather than "missing feature
// windows-vm"; a pull says how far it got.
func TestAWindowsVMJobSaysWhyTheImageIsntReady(t *testing.T) {
	now := time.Now()
	laptop := nativeWindows("zenbook-windows")
	on := true
	laptop.WindowsVMs = &on
	laptop.Readiness = []model.ReadyItem{{What: "Windows image", Detail: ImageFailed + "the test VM didn't answer over SSH; next try in 9 min"}}
	const want = "the Windows image isn't ready on zenbook-windows: the test VM didn't answer over SSH; next try in 9 min"
	if got := WindowsImageWhy(laptop); got != want {
		t.Fatalf("%q", got)
	}
	vmJob := model.Job{Needs: model.Needs{Features: []string{"windows-vm"}}, SnapshotRef: "s", WorkDir: "/w"}
	if r := Refuse(laptop, Usage{}, vmJob, vmJob.Needs, now); r.State != want || !r.Busy {
		t.Fatalf("windows-vm: %+v", r)
	}
	declared := model.Job{Needs: model.Needs{Features: []string{"windows"}}, WindowsSetup: "x", SnapshotRef: "s", WorkDir: "/w"}
	if r := Refuse(laptop, Usage{}, declared, declared.Needs, now); r.State != want {
		t.Fatalf("declared: %+v", r)
	}
	if why, ok := WindowsWait([]model.Machine{laptop}, declared, declared.Needs.Features); !ok || why != "needs windows: "+want {
		t.Fatalf("%q", why)
	}

	laptop.Readiness = []model.ReadyItem{{What: "Windows image", Detail: "downloading the Windows image: 3.1 of 9.3 GB", Percent: 33}}
	if r := Refuse(laptop, Usage{}, vmJob, vmJob.Needs, now); r.State != "downloading the Windows image: 3.1 of 9.3 GB" {
		t.Fatalf("pulling: %+v", r)
	}
	off := laptop
	off.WindowsVMs = nil
	if r := Refuse(off, Usage{}, vmJob, vmJob.Needs, now); r.State != "missing feature windows-vm" {
		t.Fatalf("off: %+v", r)
	}
}
