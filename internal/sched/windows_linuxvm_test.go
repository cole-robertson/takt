package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// windowsWithWSL is a Windows machine with its Linux VM on and ready: WSL 2
// gives it 12 cores and 16 GB of the machine's 24 and 32 GB.
func windowsWithWSL(name string) model.Machine {
	on := true
	m := nativeWindows(name)
	m.LinuxVM = &on
	m.Features = append(m.Features, "linux-vm", "linux", "docker")
	m.Docker = &model.DockerEngine{Platform: "linux/amd64", CPUs: 12, MemMB: 16384, Compose: true}
	return m
}

func containerJob(id string, cores, memMB int, features ...string) model.Job {
	return model.Job{ID: id, State: model.StateQueued, CreatedAt: time.Now(), SnapshotRef: "refs/takt/snap-1", WorkDir: "/w",
		Container: &model.Container{Image: "debian"}, Needs: model.Needs{Cores: cores, MemMB: memMB, Features: features}}
}

// A container job lands on a Windows machine whose Linux VM is ready, runs
// in that VM, and is reserved against both the machine and the VM.
func TestContainerJobsRunInAWindowsMachinesLinuxVM(t *testing.T) {
	now := time.Now()
	win := windowsWithWSL("laptop-windows")
	job := containerJob("c", 4, 4096)
	if !MachineFitsStatic(win, job, job.Needs, now) || !MachineFitsNow(win, Usage{}, job, job.Needs, now) {
		t.Fatalf("refused: %s", explainRefusal(win, Usage{}, job, job.Needs, now))
	}
	if !InDockerVM(win, job) || VMKind(win, job) != VMLinux {
		t.Fatalf("not in the Linux VM: %q", VMKind(win, job))
	}
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{win}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "laptop-windows" {
		t.Fatalf("%+v", acts)
	}
	// It asks for Linux: the VM is Linux.
	linuxJob := containerJob("l", 2, 2048, "linux")
	if !MachineFitsStatic(win, linuxJob, linuxJob.Needs, now) {
		t.Fatalf("refused a container job asking for linux: %s", explainRefusal(win, Usage{}, linuxJob, linuxJob.Needs, now))
	}
	// The VM's memory holds: 14 GB of its 16 reserved, a 4 GB job waits.
	if MachineFitsNow(win, Usage{Jobs: 1, Cores: 2, MemMB: 14336, VMMemMB: 14336}, job, job.Needs, now) {
		t.Fatal("placed past the VM's memory")
	}
	why := explainRefusal(win, Usage{Jobs: 1, Cores: 2, MemMB: 14336, VMMemMB: 14336}, job, job.Needs, now)
	if !strings.Contains(why, "Linux VM has 2 GB of 16 GB memory free") {
		t.Fatalf("%q", why)
	}
	// Bigger than the VM ever is: never there, and it says the VM's size.
	big := containerJob("b", 4, 20480)
	if MachineFitsStatic(win, big, big.Needs, now) {
		t.Fatal("placed a job bigger than the VM")
	}
	if why := explainRefusal(win, Usage{}, big, big.Needs, now); !strings.Contains(why, "Linux VM has 16 GB memory") {
		t.Fatalf("%q", why)
	}
	if lim, _, _, ok := MemLimit([]model.Machine{win}, big); !ok || lim != 16384 {
		t.Fatalf("MemLimit %d %v", lim, ok)
	}
}

// Without its Linux VM a Windows machine takes no container jobs, and says
// why; nor without Git for Windows, which receives the job's code.
func TestAWindowsMachineWithoutItsLinuxVMTakesNoContainerJobs(t *testing.T) {
	now := time.Now()
	job := containerJob("c", 2, 2048)
	win := nativeWindows("laptop-windows")
	if MachineFitsStatic(win, job, job.Needs, now) || RunsKind(win, job, job.Needs) {
		t.Fatal("a container job placed on a Windows machine without its Linux VM")
	}
	if why := explainRefusal(win, Usage{}, job, job.Needs, now); !strings.Contains(why, "only in its Linux VM (WSL 2), which can't run yet: its worker is too old") {
		t.Fatalf("%q", why)
	}
	// Its worker says what it lacks: the wait says what to do, as takt
	// doctor does (seen: a first container job waited 7 minutes on "off
	// or not ready", with no next step).
	noWSL := nativeWindows("takt-win")
	on := true
	noWSL.LinuxVM = &on
	noWSL.LinuxVMHost = &model.HostCheck{Missing: "WSL isn't installed", Fix: "wsl --install --no-distribution (in PowerShell or cmd as administrator, once; it also turns the Virtual Machine Platform on), then restart Windows"}
	if why := explainRefusal(noWSL, Usage{}, job, job.Needs, now); !strings.Contains(why, "which can't run yet: WSL isn't installed; wsl --install --no-distribution (in PowerShell or cmd as administrator") || strings.Contains(why, "--linux-vm on") {
		t.Fatalf("%q", why)
	}
	off := false
	noWSL.LinuxVM = &off
	if why := explainRefusal(noWSL, Usage{}, job, job.Needs, now); !strings.HasSuffix(why, "then restart Windows, then takt machine set takt-win --linux-vm on") {
		t.Fatalf("%q", why)
	}
	noWSL.LinuxVMHost = &model.HostCheck{}
	if why := explainRefusal(noWSL, Usage{}, job, job.Needs, now); !strings.Contains(why, "which is off (takt machine set takt-win --linux-vm on)") {
		t.Fatalf("%q", why)
	}
	noWSL.LinuxVM = &on
	if why := explainRefusal(noWSL, Usage{}, job, job.Needs, now); !strings.Contains(why, "which is getting ready") {
		t.Fatalf("%q", why)
	}
	// Its worker sets the distro up before it offers linux, and says so;
	// a setup that failed says why, instead of a job lost with it.
	noWSL.Readiness = []model.ReadyItem{{What: "Linux VM", Detail: "setting up WSL 2 distro takt-linux (once, a few minutes)", Blocking: true}}
	if why := explainRefusal(noWSL, Usage{}, job, job.Needs, now); !strings.Contains(why, "which is getting ready (setting up WSL 2 distro takt-linux (once, a few minutes))") {
		t.Fatalf("%q", why)
	}
	noWSL.Readiness = []model.ReadyItem{{What: "Linux VM", Detail: model.SetupFailed + "installing takt 0.1.0 in the distro: no space; Takt tries again in 9 min, or when takt doctor runs", Blocking: true}}
	if why := explainRefusal(noWSL, Usage{}, job, job.Needs, now); !strings.Contains(why, "(WSL 2), which couldn't set itself up: installing takt 0.1.0 in the distro: no space; Takt tries again in 9 min") {
		t.Fatalf("%q", why)
	}
	noWSL.Readiness = nil
	noGit := windowsWithWSL("laptop-windows")
	noGit.Features = []string{"windows", "amd64", "powershell", "linux-vm", "linux", "docker"}
	if MachineFitsStatic(noGit, job, job.Needs, now) {
		t.Fatal("placed without Git for Windows")
	}
	if why := explainRefusal(noGit, Usage{}, job, job.Needs, now); !strings.Contains(why, "needs Git for Windows to receive jobs' code") {
		t.Fatalf("%q", why)
	}
	// Its Linux is the VM's: a job that isn't a container never gets it,
	// --here included, and Windows jobs still run natively.
	vmd := windowsWithWSL("laptop-windows")
	here := model.Job{ID: "h", Here: true, Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"linux"}}}
	if MachineFitsStatic(vmd, here, here.Needs, now) || RunsKind(vmd, here, here.Needs) {
		t.Fatal("a --here job asking for linux ran on Windows itself")
	}
	// Its GPUs are Windows': a container job that wants one goes elsewhere.
	gpu := windowsWithWSL("laptop-windows")
	gpu.Features = append(gpu.Features, "cuda", "nvenc")
	cuda := containerJob("g", 2, 2048, "cuda")
	devGPU := containerJob("d", 2, 2048)
	devGPU.Container.GPU = true
	for _, j := range []model.Job{cuda, devGPU} {
		if MachineFitsStatic(gpu, j, j.Needs, now) || RunsKind(gpu, j, j.Needs) {
			t.Fatalf("%s: a GPU container job placed in WSL", j.ID)
		}
		if why := explainRefusal(gpu, Usage{}, j, j.Needs, now); !strings.Contains(why, "gives containers no GPU") {
			t.Fatalf("%s: %q", j.ID, why)
		}
	}
	winJob := model.Job{ID: "w", SnapshotRef: "x", WorkDir: "/w", Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"windows"}}}
	if !MachineFitsStatic(vmd, winJob, winJob.Needs, now) || InDockerVM(vmd, winJob) {
		t.Fatal("the Linux VM changed how Windows jobs run")
	}
}

// Interactive mode holds for container jobs on a Windows laptop: the cores
// and memory kept for the person count, whatever the VM's size.
func TestInteractiveModeHoldsForAWindowsLaptopsLinuxVM(t *testing.T) {
	now := time.Now()
	win := windowsWithWSL("laptop-windows")
	win.Laptop = true // Interactive unless turned off
	win.Cores = 8
	job := containerJob("c", 4, 2048)
	if !MachineFitsNow(win, Usage{}, job, job.Needs, now) {
		t.Fatalf("%s", explainRefusal(win, Usage{}, job, job.Needs, now))
	}
	if MachineFitsNow(win, Usage{Jobs: 1, Cores: 5}, job, job.Needs, now) {
		t.Fatal("booked the cores Interactive mode keeps")
	}
	if why := explainRefusal(win, Usage{Jobs: 1, Cores: 5}, job, job.Needs, now); !strings.Contains(why, "kept for interactive use") {
		t.Fatalf("%q", why)
	}
}
