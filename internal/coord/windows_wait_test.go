package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A Windows job waiting for a host to build its image says so, with how far
// the build is; with no machine that has Windows VMs on, how to turn them on.
func TestWaitReasonForAWindowsJobNamesTheImageBuild(t *testing.T) {
	on := true
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", OS: "linux", WindowsVMs: &on, Cores: 24, MemTotalMB: 61440, MemAvailMB: 40000, Online: true,
			Features: []string{"linux", "kvm"}, Docker: &model.DockerEngine{},
			Readiness: []model.ReadyItem{{What: "Windows image", Detail: "downloading Windows 34% of 7.7 GB", Percent: 34}}}},
	}
	j := model.Job{ID: "j", Priority: model.PriorityCheck, SnapshotRef: "x", WorkDir: "/w", Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}}}
	want := "needs windows: workstation is building its Windows image (34%)"
	if got := explainWaitReason(j, ms, map[string]sched.Usage{}, "", nil, false, time.Now()); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	// With Windows VMs off everywhere, it says how to turn them on.
	ms[0].WindowsVMs = nil
	if got := explainWaitReason(j, ms, map[string]sched.Usage{}, "", nil, false, time.Now()); got != sched.WindowsVMsOff {
		t.Fatalf("none on: %q", got)
	}
}

// A windows-vm job on a fleet of one Windows PC said "needs windows: no
// machine has Windows VMs on", named no PC, and offered windows-native,
// which takt run --help doesn't list. It names the PC and what it lacks,
// as takt capabilities does, and the way out --help lists.
func TestAWindowsVMJobNamesThePCAndWhatItLacks(t *testing.T) {
	pc := model.MachineStatus{Machine: model.Machine{Name: "takt-win", OS: "windows", Arch: "amd64", Cores: 2, MemTotalMB: 4091, MemAvailMB: 2226, Online: true,
		Features:      []string{"windows", "amd64", "git", "powershell"},
		WindowsVMHost: &model.HostCheck{Missing: "the Windows Hypervisor Platform is on but its hypervisor isn't running; QEMU for Windows isn't installed", Fix: "restart Windows, then install QEMU for Windows from https://qemu.weilnetz.de/w64/"}}}
	j := model.Job{ID: "j", Priority: model.PriorityCheck, SnapshotRef: "x", WorkDir: "/w", CreatedAt: time.Now(), Needs: model.Needs{Features: []string{"windows-vm"}}}
	got := explainWaitReason(j, []model.MachineStatus{pc}, map[string]sched.Usage{}, "", nil, false, time.Now())
	want := "needs windows-vm: takt-win can't run Windows VMs yet: the Windows Hypervisor Platform is on but its hypervisor isn't running; QEMU for Windows isn't installed (restart Windows, then install QEMU for Windows from https://qemu.weilnetz.de/w64/, then takt machine set takt-win --windows on); or ask --feature windows to run it on takt-win itself"
	if got != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
	if strings.Contains(got, "windows-native") {
		t.Fatalf("%q", got)
	}
}
