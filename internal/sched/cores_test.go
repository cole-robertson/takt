package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestBusyReservationsAdmitMoreWhileTheCPUIsIdle(t *testing.T) {
	m := model.Machine{Name: "local", Cores: 24, MemTotalMB: 61440, MemAvailMB: 30000, Online: true}
	reserved := usage{cores: 31, memMB: 32768, jobs: 4}
	job := model.Job{ID: "j", Kind: "dashboard test"}
	n := model.Needs{Cores: 2, MemMB: 2048}

	m.CPUUsePct = 16
	if !MachineFitsNow(m, reserved, job, n, time.Now()) {
		t.Fatal("31 of 24 cores reserved at 16% CPU should still take a 2-core job")
	}
	if got := ExplainRefusal(m, MachineUsage{Cores: 31, MemMB: 32768, Jobs: 4}, job, n, nil, time.Now()); got != "" {
		t.Fatalf("refusal %q for a job that fits", got)
	}

	m.CPUUsePct = 84
	if MachineFitsNow(m, reserved, job, n, time.Now()) {
		t.Fatal("a machine 84% busy took a job that would push it past 85%")
	}
	if got := ExplainRefusal(m, MachineUsage{Cores: 31, MemMB: 32768, Jobs: 4}, job, model.Needs{Cores: 2, MemMB: 2048}, nil, time.Now()); !strings.Contains(got, "0 of 24 cores free and CPU 84% busy, needs 1") {
		t.Fatalf("refusal %q", got)
	}

	m.CPUUsePct = 5
	if MachineFitsNow(m, usage{cores: 47}, job, n, time.Now()) {
		t.Fatal("reservations went past 2x the machine's cores")
	}
	// Jobs placed this round count before the CPU reading shows them.
	m.CPUUsePct = 30
	if MachineFitsNow(m, usage{cores: 40, freshCores: 12}, job, model.Needs{Cores: 2, MemMB: 2048}, time.Now()) {
		t.Fatal("a round placed 14 cores on 24 at 30% CPU and kept going")
	}
}

func TestLearnedCoresFollowTheAverageNotTheBurst(t *testing.T) {
	hist := map[string]model.HistoryStats{"system\x00flow": {Kind: "system", Machine: "flow", Samples: 6, SizeRuns: 6, PeakMemMB: 9000, P95AvgCores: 1.2}}
	n := EffectiveNeeds(model.Job{Kind: "system", Needs: model.Needs{Cores: 4, MemMB: 9216}}, hist)
	if n.Cores != 2 {
		t.Fatalf("got %d cores, want 2 (1.2 average + 25%%, rounded up)", n.Cores)
	}
}

func TestAsksNoMachineWillEverHaveAreRefused(t *testing.T) {
	machines := []model.Machine{
		{Name: "chalk", Cores: 24, MemTotalMB: 61669, Features: []string{"linux"}},
		{Name: "flow", Cores: 12, MemTotalMB: 31736, Features: []string{"linux", "gpu"}},
		{Name: "mac-mini", OS: "darwin", Cores: 10, MemTotalMB: 16384, Features: []string{"darwin"}},
	}
	job := func(mb int, feats ...string) model.Job {
		return model.Job{Needs: model.Needs{MemMB: mb, Features: feats}}
	}
	// chalk: 61669 less 6166 kept for the system.
	if why := RefuseOversized(machines, job(65536)); !strings.Contains(why, "64.0 GB asked") || !strings.Contains(why, "54.2 GB on chalk") || !strings.Contains(why, "at most 54G") {
		t.Fatalf("64G: %q", why)
	}
	if why := RefuseOversized(machines, job(50000)); why != "" {
		t.Fatalf("50G fits chalk: %q", why)
	}
	// Only flow has a GPU: 31736 less 3173.
	if why := RefuseOversized(machines, job(30000, "gpu")); !strings.Contains(why, "on flow") {
		t.Fatalf("30G gpu: %q", why)
	}
	if why := RefuseOversized(machines, job(0)); why != "" {
		t.Fatalf("unsized: %q", why)
	}
	if why := RefuseOversized(machines, job(65536, "windows")); why != "" {
		t.Fatalf("no machine can run it at all is another error: %q", why)
	}
}

func TestStockMacTakesNoJobsUntilTartVMs(t *testing.T) {
	mac := model.Machine{Name: "mac-mini", OS: "darwin", Link: true, Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 14000, Features: []string{"darwin", "ruby"}}
	job := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512}}
	if MachineFitsStatic(mac, job, job.Needs, time.Now()) {
		t.Fatal("a stock Mac took a host job")
	}
	if why := ExplainRefusal(mac, MachineUsage{}, job, job.Needs, nil, time.Now()); !strings.Contains(why, "Tart") {
		t.Fatalf("reason %q", why)
	}
}

func TestAMacWithVMsTakesOnlyMacJobsTwoAtATime(t *testing.T) {
	mac := model.Machine{Name: "mac-mini", OS: "darwin", Link: true, Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 12000, Features: []string{"darwin", "arm64", "macos-vm", "macos-vm-xcode"}}
	ios := model.Job{Needs: model.Needs{Cores: 4, MemMB: 4096, Features: []string{"darwin", "xcode", "ios-simulator"}, RequiredTools: []string{"bundle"}}}
	linux := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512}}
	if !MachineFitsNow(mac, usage{}, ios, ios.Needs, time.Now()) {
		t.Fatalf("an Xcode job didn't fit a Mac with VMs: %s", ExplainRefusal(mac, MachineUsage{}, ios, ios.Needs, nil, time.Now()))
	}
	if MachineFitsStatic(mac, linux, linux.Needs, time.Now()) {
		t.Fatal("a Linux host job landed on the Mac instead of its Linux VM")
	}
	if MachineFitsNow(mac, usage{jobs: 2, macJobs: 2, cores: 4, memMB: 8192}, ios, ios.Needs, time.Now()) {
		t.Fatal("a third macOS VM started")
	}
	base := mac
	base.Features = []string{"darwin", "arm64", "macos-vm"} // no Xcode image yet
	clippy := model.Job{Needs: model.Needs{Cores: 4, MemMB: 4096, Features: []string{"darwin"}}}
	if !MachineFitsStatic(base, clippy, clippy.Needs, time.Now()) {
		t.Fatal("a plain macOS job waited for the Xcode image")
	}
	if MachineFitsStatic(base, ios, ios.Needs, time.Now()) {
		t.Fatal("an Xcode job landed where only the base image is")
	}
}

func TestAMacRunsContainerJobsInItsLinuxVM(t *testing.T) {
	mac := model.Machine{Name: "mac-mini", OS: "darwin", Arch: "arm64", Link: true, Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 14000,
		Features: []string{"darwin", "arm64", "linux-vm", "docker"},
		Docker:   &model.DockerEngine{Platform: "linux/arm64", CPUs: 6, MemMB: 8192, Compose: true}}
	box := model.Job{Container: &model.Container{Image: "alpine:3.20"}, Needs: model.Needs{Cores: 2, MemMB: 2048}}
	if WaitsForVMs(mac) {
		t.Fatal("a Mac with its Linux VM still waits")
	}
	if !MachineFitsNow(mac, usage{jobs: 2, macJobs: 2}, box, box.Needs, time.Now()) {
		t.Fatalf("a container job didn't fit the Linux VM: %s", ExplainRefusal(mac, MachineUsage{Jobs: 2, MacJobs: 2}, box, box.Needs, nil, time.Now()))
	}
	// Reserved against the VM's 8 GB, not the Mac's 16.
	big := model.Job{Container: &model.Container{Image: "alpine:3.20"}, Needs: model.Needs{Cores: 2, MemMB: 12288}}
	if MachineFitsStatic(mac, big, big.Needs, time.Now()) {
		t.Fatal("a 12 GB container job fit an 8 GB VM")
	}
	host := model.Job{Needs: model.Needs{Cores: 1, MemMB: 512}}
	if MachineFitsStatic(mac, host, host.Needs, time.Now()) {
		t.Fatal("a host job landed on the stock Mac")
	}
	xcode := model.Job{Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"darwin"}}}
	if MachineFitsStatic(mac, xcode, xcode.Needs, time.Now()) {
		t.Fatal("a macOS job landed before the macOS image is here")
	}
}
