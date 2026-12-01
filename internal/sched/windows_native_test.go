package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func nativeWindows(name string) model.Machine {
	return model.Machine{Name: name, OS: "windows", Arch: "amd64", Link: true, Online: true, Cores: 24, MemTotalMB: 32768, MemAvailMB: 20000,
		Features: []string{"windows", "amd64", "powershell", "git"}}
}

// A Windows machine that joined runs Windows jobs natively, and is where
// they go when it has room: it starts them at once, where a VM boots for
// minutes. It takes no other jobs, and isn't held to the VM limit.
func TestWindowsJobsPreferAWindowsMachine(t *testing.T) {
	now := time.Now()
	job := model.Job{ID: "w", State: model.StateQueued, CreatedAt: now, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}}, SnapshotRef: "refs/takt/snap-1", WorkDir: "/w"}
	host := winHost("workstation", "windows", "windows-vm")
	win := nativeWindows("laptop-windows")

	if !InWindowsVM(host, job) || InWindowsVM(win, job) {
		t.Fatal("InWindowsVM")
	}
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{host, win}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "laptop-windows" {
		t.Fatalf("not on the Windows machine: %+v", acts)
	}
	// Placement stays by needs: with no room there, the VM host takes it.
	small := win
	small.MemTotalMB, small.MemAvailMB = 4096, 2000
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{host, small}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "workstation" {
		t.Fatalf("didn't fall back to the VM host: %+v", acts)
	}
	// Offline, the VM host takes it too.
	off := win
	off.Online = false
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{host, off}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Machine != "workstation" {
		t.Fatalf("%+v", acts)
	}

	// The VM limit is a KVM host's: a Windows machine runs more.
	if !MachineFitsNow(win, usage{jobs: 2, winJobs: 2, cores: 4, memMB: 8192}, job, job.Needs, now) {
		t.Fatalf("held to the VM limit: %s", ExplainRefusal(win, MachineUsage{Jobs: 2, WinJobs: 2, Cores: 4, MemMB: 8192}, job, job.Needs, now))
	}
	running := []model.Job{
		{ID: "r1", State: model.StateRunning, Machine: "laptop-windows", Needs: job.Needs, SnapshotRef: "x", WorkDir: "/w"},
		{ID: "r2", State: model.StateRunning, Machine: "laptop-windows", Needs: job.Needs, SnapshotRef: "x", WorkDir: "/w"},
	}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{win}, Running: running, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Machine != "laptop-windows" {
		t.Fatalf("%+v", acts)
	}

	// A job that doesn't ask for Windows never lands there.
	linuxJob := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"amd64"}}, SnapshotRef: "x", WorkDir: "/w"}
	if MachineFitsStatic(win, linuxJob, linuxJob.Needs, now) {
		t.Fatal("a Linux job placed on a Windows machine")
	}
	if why := ExplainRefusal(win, MachineUsage{}, linuxJob, linuxJob.Needs, now); !strings.Contains(why, "it runs Windows jobs (--feature windows)") {
		t.Fatalf("%q", why)
	}
	// A Windows job's own VM isn't a Windows machine of the fleet.
	vm := nativeWindows("win-abc-r0")
	vm.EphemeralJob = "abc"
	if NativeWindows(vm) || MachineFitsStatic(vm, job, job.Needs, now) {
		t.Fatal("a job's VM took another job")
	}
	// With a Windows machine, a waiting Windows job is explained the usual way.
	if _, ok := WindowsVMWait([]model.Machine{off}, job.Needs.Features); ok {
		t.Fatal("said no machine runs Windows jobs")
	}
}
