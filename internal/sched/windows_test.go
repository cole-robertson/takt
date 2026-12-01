package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func winHost(name string, features ...string) model.Machine {
	on := true
	return model.Machine{Name: name, OS: "linux", Arch: "amd64", Link: true, Online: true, WindowsVMs: &on, Cores: 24, MemTotalMB: 61440, MemAvailMB: 50000,
		Features: append([]string{"linux", "amd64", "kvm", "docker"}, features...), Docker: &model.DockerEngine{CPUs: 24, MemMB: 61440}}
}

// A Windows job goes to a KVM host whose image is ready, never to one
// still building it, nor to a Windows machine that can't check it out (no
// Git for Windows), and at most two run on one host.
func TestWindowsJobsGoWhereTheImageIsReady(t *testing.T) {
	now := time.Now()
	job := model.Job{Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}}, SnapshotRef: "refs/takt/snap-1", WorkDir: "/w"}
	ready := winHost("workstation", "windows", "windows-vm")
	building := winHost("gpubox")
	laptop := model.Machine{Name: "laptop", OS: "windows", Arch: "amd64", Link: true, Online: true, Cores: 8, MemTotalMB: 16384, MemAvailMB: 12000,
		Features: []string{"windows", "amd64", "docker"}, Docker: &model.DockerEngine{}}

	if !IsWindowsVMJob(job) {
		t.Fatal("not a Windows VM job")
	}
	if !MachineFitsNow(ready, usage{}, job, job.Needs, now) {
		t.Fatalf("didn't fit a host with its image: %s", ExplainRefusal(ready, MachineUsage{}, job, job.Needs, now))
	}
	if MachineFitsStatic(building, job, job.Needs, now) {
		t.Fatal("placed on a host still building its image")
	}
	if MachineFitsStatic(laptop, job, job.Needs, now) {
		t.Fatal("placed on a Windows machine without Git for Windows")
	}
	if why := ExplainRefusal(laptop, MachineUsage{}, job, job.Needs, now); why != "needs Git for Windows to check jobs out (see the note on laptop)" {
		t.Fatalf("laptop: %q", why)
	}
	if MachineFitsNow(ready, usage{jobs: 2, winJobs: 2, cores: 4, memMB: 8192}, job, job.Needs, now) {
		t.Fatal("a third Windows VM started")
	}
	r := Refuse(ready, MachineUsage{Jobs: 2, WinJobs: 2, Cores: 4, MemMB: 8192}, job, job.Needs, now)
	if !r.Busy || !strings.Contains(r.State, "runs 2 Windows VMs already") {
		t.Fatalf("%+v", r)
	}

	// Plan counts running Windows VMs per host.
	running := []model.Job{
		{ID: "a", State: model.StateRunning, Machine: "workstation", Needs: job.Needs, SnapshotRef: "x", WorkDir: "/w"},
		{ID: "b", State: model.StateRunning, Machine: "workstation", Needs: job.Needs, SnapshotRef: "x", WorkDir: "/w"},
	}
	for i := range running {
		running[i].Needs.Features = []string{"windows"}
	}
	queued := job
	queued.ID, queued.State, queued.CreatedAt = "c", model.StateQueued, now
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{ready, building}, Running: running, Queued: []model.Job{queued}})
	for _, a := range acts {
		if a.Kind == ActionStart {
			t.Fatalf("started a third Windows VM: %+v", a)
		}
	}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{ready, building}, Running: running[:1], Queued: []model.Job{queued}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "workstation" {
		t.Fatalf("%+v", acts)
	}

	// A container job and a --here job asking for windows aren't VM jobs.
	if IsWindowsVMJob(model.Job{Container: &model.Container{}, Needs: job.Needs}) || IsWindowsVMJob(model.Job{Here: true, Needs: job.Needs}) {
		t.Fatal("counted as a Windows VM")
	}
}

// A Windows job that asks for less than Windows 11 needs reserves what its
// VM gets.
func TestAWindowsVMReservesWhatWindowsNeeds(t *testing.T) {
	j := model.Job{Needs: model.Needs{Features: []string{"windows"}}, SnapshotRef: "x", WorkDir: "/w"}
	if n := EffectiveNeeds(j, nil); n.MemMB != 4096 || n.Cores != 2 {
		t.Fatalf("%+v", n)
	}
	j.Needs.MemMB, j.Needs.Cores = 16384, 8
	if n := EffectiveNeeds(j, nil); n.MemMB != 16384 || n.Cores != 8 {
		t.Fatalf("%+v", n)
	}
	// History measured the runner (12 MB), not the VM: it doesn't shrink it.
	j.Kind = "win"
	hist := map[string]model.HistoryStats{"win": {Kind: "win", Samples: 5, SizeRuns: 5, PeakMemMB: 12, P95MemMB: 12}}
	if n := EffectiveNeeds(j, hist); n.MemMB != 16384 {
		t.Fatalf("learned down to %+v", n)
	}
}

func TestWindowsWaitSaysWhatTheHostsAreDoing(t *testing.T) {
	workstation := winHost("workstation")
	workstation.Readiness = []model.ReadyItem{{What: "Windows image", Detail: "downloading Windows 34% of 7.7 GB", Percent: 34}}
	gpubox := winHost("gpubox")
	gpubox.Readiness = []model.ReadyItem{{What: "Windows VMs", Detail: "need virsh", Fix: "sudo pacman -S --needed libvirt"}}
	lap := winHost("laptop")
	lap.Readiness = []model.ReadyItem{{What: "Windows image", Detail: "installing Windows, 6.1 GB written"}}
	feats := []string{"windows"}

	cases := []struct {
		ms   []model.Machine
		want string
	}{
		{[]model.Machine{workstation}, "needs windows: workstation is building its Windows image (34%)"},
		{[]model.Machine{gpubox, workstation}, "needs windows: workstation is building its Windows image (34%) · gpubox needs setup for Windows VMs (see the note on gpubox)"},
		{[]model.Machine{lap}, "needs windows: laptop is building its Windows image (installing Windows, 6.1 GB written)"},
		{[]model.Machine{winHost("workstation")}, "needs windows: no machine runs Windows VMs (an x86_64 machine does once it has what its note says: libvirt on Linux with KVM, QEMU and the Hypervisor Platform on Windows)"},
	}
	for _, c := range cases {
		if got, ok := WindowsVMWait(c.ms, feats); !ok || got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
	failed := winHost("workstation")
	failed.Readiness = []model.ReadyItem{{What: "Windows image", Detail: "the build failed: no answer; Takt tries again at 15:04"}}
	if got, _ := WindowsVMWait([]model.Machine{failed}, feats); got != "needs windows: workstation's Windows image build failed (see the note on workstation)" {
		t.Errorf("%q", got)
	}
	if _, ok := WindowsVMWait([]model.Machine{winHost("workstation", "windows", "windows-vm")}, feats); ok {
		t.Error("a ready host is no reason to wait")
	}
	if _, ok := WindowsVMWait([]model.Machine{workstation}, []string{"cuda"}); ok {
		t.Error("a job that doesn't ask for Windows")
	}
	// Windows VMs are off unless someone turns them on: with none on, the
	// reason says how, whatever the KVM hosts are doing.
	off := workstation
	off.WindowsVMs = nil
	if got, ok := WindowsVMWait([]model.Machine{off, {Name: "mac", OS: "darwin"}}, feats); !ok || got != WindowsVMsOff {
		t.Errorf("none on: %q", got)
	}
	if !strings.Contains(WindowsVMsOff, "no machine has Windows VMs on") {
		t.Error(WindowsVMsOff)
	}
}
