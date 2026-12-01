package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

// linuxDocker is a Linux machine running containers on its own Docker,
// smaller than the VM hosts so it never wins on free room alone.
func linuxDocker(name string) model.Machine {
	return model.Machine{Name: name, OS: "linux", Arch: "amd64", Online: true, Cores: 8, MemTotalMB: 16384, MemAvailMB: 14000,
		Features: []string{"linux", "amd64", "docker"}, Docker: &model.DockerEngine{Platform: "linux/amd64", CPUs: 8, MemMB: 16384, Compose: true}}
}

func macWithLinuxVM(name string) model.Machine {
	return model.Machine{Name: name, OS: "darwin", Arch: "amd64", Online: true, Cores: 24, MemTotalMB: 65536, MemAvailMB: 60000,
		Features: []string{"darwin", "amd64", "linux-vm", "docker"},
		Docker:   &model.DockerEngine{Platform: "linux/amd64", CPUs: 20, MemMB: 32768, Compose: true}}
}

func placed(t *testing.T, snap Snapshot) Action {
	t.Helper()
	if snap.Now.IsZero() {
		snap.Now = time.Now()
	}
	acts := Plan(snap)
	if len(acts) != 1 {
		t.Fatalf("want one action, got %+v", acts)
	}
	return acts[0]
}

func busyWith(machine string, cores, memMB int) model.Job {
	return model.Job{ID: "busy-" + machine, State: model.StateRunning, Machine: machine, Needs: model.Needs{Cores: cores, MemMB: memMB}}
}

// A container job runs on a Linux machine's own Docker when one has room,
// though a Mac's Linux VM or a Windows machine's WSL 2 has more free: no
// VM to share a host with.
func TestContainerJobsPreferALinuxMachinesOwnDocker(t *testing.T) {
	job := containerJob("c", 2, 2048)
	fleet := []model.Machine{macWithLinuxVM("mac"), windowsWithWSL("pc"), linuxDocker("box")}
	if a := placed(t, Snapshot{Machines: fleet, Queued: []model.Job{job}}); a.Kind != ActionStart || a.Machine != "box" || a.Reason != "" {
		t.Fatalf("not on the Linux machine: %+v", a)
	}

	// Full there, it runs in a VM now rather than wait, and says why.
	full := []model.Job{busyWith("box", 8, 14000)}
	a := placed(t, Snapshot{Machines: []model.Machine{linuxDocker("box"), windowsWithWSL("pc")}, Running: full, Queued: []model.Job{job}})
	if a.Kind != ActionStart || a.Machine != "pc" || a.Reason != "running in WSL2 on pc: no Linux machine has room" {
		t.Fatalf("WSL2: %+v", a)
	}
	a = placed(t, Snapshot{Machines: []model.Machine{linuxDocker("box"), macWithLinuxVM("mac")}, Running: full, Queued: []model.Job{job}})
	if a.Kind != ActionStart || a.Machine != "mac" || a.Reason != "running in the Linux VM on mac: no Linux machine has room" {
		t.Fatalf("Mac: %+v", a)
	}

	// With no Linux machine in the fleet there is nothing to explain.
	a = placed(t, Snapshot{Machines: []model.Machine{windowsWithWSL("pc")}, Queued: []model.Job{job}})
	if a.Machine != "pc" || a.Reason != "" {
		t.Fatalf("%+v", a)
	}
}

// Native first is a tie-breaker within an overcommit class: a VM host
// with room beats a Linux machine that would overcommit, and when both
// would, the Linux machine wins.
func TestNativeFirstNeverOvercommits(t *testing.T) {
	job := containerJob("c", 2, 2048)
	box, pc := linuxDocker("box"), windowsWithWSL("pc")
	box.CPUUsePct = 10 // reservations past its cores are admitted while it idles
	running := []model.Job{busyWith("box", 8, 4096)}
	if !MachineFitsNow(box, Usage{Jobs: 1, Cores: 8, MemMB: 4096}, job, job.Needs, time.Now()) {
		t.Fatal("setup: the Linux machine has no room even overcommitted")
	}
	a := placed(t, Snapshot{Machines: []model.Machine{box, pc}, Running: running, Queued: []model.Job{job}})
	if a.Kind != ActionStart || a.Machine != "pc" ||
		a.Reason != "running in WSL2 on pc: every Linux machine with room would have to overcommit its cores" {
		t.Fatalf("%+v", a)
	}

	running = append(running, busyWith("pc", 24, 4096))
	if a := placed(t, Snapshot{Machines: []model.Machine{box, pc}, Running: running, Queued: []model.Job{job}}); a.Machine != "box" || a.Reason != "" {
		t.Fatalf("both overcommit: %+v", a)
	}
}

// A sleeping Linux machine isn't woken to avoid a VM that has room now.
func TestNativeFirstWakesNoMachineAVMHostCanSpare(t *testing.T) {
	now := time.Now()
	job := containerJob("c", 2, 2048)
	box := linuxDocker("box")
	box.Online, box.AutoSleep, box.AsleepSince = false, true, now.Add(-time.Hour)
	box.Power = &power.Info{Wakeable: true, CanSuspend: true}
	if !WakeableForWork(box) {
		t.Fatal("setup: not wakeable")
	}
	a := placed(t, Snapshot{Now: now, Machines: []model.Machine{box, windowsWithWSL("pc")}, Queued: []model.Job{job}})
	if a.Kind != ActionStart || a.Machine != "pc" {
		t.Fatalf("waited for a wake: %+v", a)
	}
}

// A Windows job runs on a Windows machine before a Windows VM on a KVM
// host, by the same rules: in a VM when the Windows machine is full or
// would overcommit.
func TestWindowsJobsPreferAWindowsMachineWithinAnOvercommitClass(t *testing.T) {
	now := time.Now()
	job := model.Job{ID: "w", State: model.StateQueued, CreatedAt: now, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}},
		SnapshotRef: "refs/takt/snap-1", WorkDir: "/w"}
	host, win := winHost("workstation", "windows", "windows-vm"), nativeWindows("pc")
	win.CPUUsePct = 10

	if a := placed(t, Snapshot{Now: now, Machines: []model.Machine{host, win}, Queued: []model.Job{job}}); a.Machine != "pc" || a.Reason != "" {
		t.Fatalf("%+v", a)
	}
	full := []model.Job{busyWith("pc", 4, 30000)}
	a := placed(t, Snapshot{Now: now, Machines: []model.Machine{host, win}, Running: full, Queued: []model.Job{job}})
	if a.Machine != "workstation" || a.Reason != "running in a Windows VM on workstation: no Windows machine has room" {
		t.Fatalf("full: %+v", a)
	}
	over := []model.Job{busyWith("pc", 24, 4096)}
	a = placed(t, Snapshot{Now: now, Machines: []model.Machine{host, win}, Running: over, Queued: []model.Job{job}})
	if a.Machine != "workstation" || !strings.Contains(a.Reason, "every Windows machine with room would have to overcommit") {
		t.Fatalf("overcommit: %+v", a)
	}
}

// A job that must run in a VM has no native machine to prefer: a declared
// project's Windows job, and a macOS job.
func TestJobsThatMustRunInAVMKeepTheSpread(t *testing.T) {
	now := time.Now()
	declared := model.Job{ID: "d", State: model.StateQueued, CreatedAt: now, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}},
		SnapshotRef: "refs/takt/snap-1", WorkDir: "/w", WindowsSetup: "winget install ruby"}
	host := winHost("workstation", "windows", "windows-vm", model.WindowsSetupFeature)
	win := nativeWindows("pc")
	win.Features = append(win.Features, "windows-vm", model.WindowsSetupFeature)
	win.WindowsVMs = on(true)
	for _, m := range []model.Machine{host, win} {
		if VMKind(m, declared) != VMWindows || inAvoidableVM(m, declared) {
			t.Fatalf("%s: %q avoidable=%v", m.Name, VMKind(m, declared), inAvoidableVM(m, declared))
		}
	}
	// The KVM host has more left after the job, so the spread gives it.
	if a := placed(t, Snapshot{Now: now, Machines: []model.Machine{win, host}, Queued: []model.Job{declared}}); a.Machine != "workstation" || a.Reason != "" {
		t.Fatalf("%+v", a)
	}
	mac := model.Machine{Name: "mac", OS: "darwin"}
	macJob := model.Job{SnapshotRef: "refs/takt/snap-1", Needs: model.Needs{Features: []string{"darwin"}}}
	if VMKind(mac, macJob) != VMMacOS || inAvoidableVM(mac, macJob) {
		t.Fatal("a macOS job's VM counted as avoidable")
	}
}
