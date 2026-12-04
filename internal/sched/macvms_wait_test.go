package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A new Mac's first container job waited with "a stock Mac; it runs jobs
// once macOS jobs run in Tart VMs", jargon to someone whose job was a Linux
// container job. It says what it waits for: this Mac's Linux VM, with the
// download under way, or the macOS VM for any other job.
func TestMacVMsNotReadyWords(t *testing.T) {
	mac := model.Machine{Name: "mac", OS: "darwin", Online: true, Cores: 8, MemTotalMB: 16384, MemAvailMB: 12000, Readiness: []model.ReadyItem{
		{What: "Linux VM image", Detail: "downloading 28% of 3.1 GB", Blocking: true},
		{What: "macOS image", Detail: "waiting to download", Blocking: true},
	}}
	box := model.Job{ID: "c", CreatedAt: time.Now(), Container: &model.Container{Image: "x"}}
	r := refuseStatic(mac, box, model.Needs{Cores: 1, MemMB: 512}, time.Now())
	if r.State != "its Linux VM is getting ready: downloading 28% of 3.1 GB (the first time takes a few minutes)" {
		t.Errorf("container job: %q", r.State)
	}
	native := model.Job{ID: "m", CreatedAt: time.Now(), Needs: model.Needs{Features: []string{"darwin"}}}
	if got := MacVMsNotReady(mac, native); !strings.HasPrefix(got, "its macOS VM is getting ready: waiting to download") {
		t.Errorf("macOS job: %q", got)
	}
	off := false
	mac.LinuxVM = &off
	if got := MacVMsNotReady(mac, box); !strings.Contains(got, "takt machine set mac --linux-vm on") {
		t.Errorf("Linux VM off: %q", got)
	}
}

// A Mac that can't run VMs says so, not that a VM is getting ready.
func TestMacVMsNotReadyCantRunVMs(t *testing.T) {
	mac := model.Machine{Name: "mac", OS: "darwin", Online: true, Readiness: []model.ReadyItem{
		{What: model.VMsUnsupportedWhat, Detail: "it is itself a virtual machine", Info: true},
	}}
	if got := MacVMsNotReady(mac, model.Job{Container: &model.Container{}}); !strings.HasPrefix(got, "this Mac can't run VMs: it is itself") {
		t.Errorf("%q", got)
	}
}
