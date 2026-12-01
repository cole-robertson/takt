package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// While a Mac has its Linux VM stopped to grow the VM's disk, its container
// jobs wait (busy, not refused for good) and its macOS jobs still start.
func TestAMacGrowingItsLinuxVMDiskHoldsContainerJobs(t *testing.T) {
	now := time.Now()
	mac := model.Machine{Name: "mac", OS: "darwin", Cores: 10, MemTotalMB: 16384, MemAvailMB: 12000, Online: true,
		Features: []string{"darwin", "macos-vm"}, Docker: &model.DockerEngine{CPUs: 6, MemMB: 8192},
		VMDisks: []model.VMDisk{{Name: "Linux VM", FreeBytes: 15 << 30, SizeBytes: 107 << 30, At: now}}}
	container := model.Job{SnapshotRef: "abc", Container: &model.Container{}}
	macJob := model.Job{SnapshotRef: "abc"}
	needs := model.Needs{Cores: 2, MemMB: 2048}
	macNeeds := model.Needs{Cores: 2, MemMB: 2048, Features: []string{"darwin"}}

	if r := Refuse(mac, Usage{}, container, needs, now); r != (Refusal{}) {
		t.Fatalf("not growing: %+v", r)
	}
	mac.VMDisks[0].GrowFromGB, mac.VMDisks[0].GrowToGB = 120, 180
	if r := Refuse(mac, Usage{}, container, needs, now); r.State != VMDiskGrowingState || !r.Busy {
		t.Fatalf("growing: %+v", r)
	}
	if r := Refuse(mac, Usage{}, macJob, macNeeds, now); r != (Refusal{}) {
		t.Fatalf("a macOS job while the Linux VM grows: %+v", r)
	}
}
