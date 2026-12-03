package coord

import (
	"testing"

	"takt.now/takt/internal/sched"
)

// A host at its Windows VM limit says so, not "full": it may have plenty
// of cores and memory free.
func TestShortStateNamesTheWindowsVMLimit(t *testing.T) {
	r := sched.Refusal{State: "runs 2 Windows VMs already, the most Takt runs on one machine", Busy: true}
	if got := shortState(r); got != "at its 2 Windows VMs" {
		t.Fatalf("%q", got)
	}
	if got := shortState(sched.Refusal{State: "0 of 24 cores free", Busy: true}); got != "full" {
		t.Fatalf("%q", got)
	}
	if got := shortState(sched.Refusal{State: sched.DiskFullState, Busy: true}); got != "disk full" {
		t.Fatalf("%q", got)
	}
}

// A Mac growing its Linux VM's disk says that, not "Linux VM full".
func TestShortStateNamesTheLinuxVMDiskGrowing(t *testing.T) {
	if got := shortState(sched.Refusal{State: sched.VMDiskGrowingState, Busy: true}); got != "Linux VM growing its disk" {
		t.Fatalf("%q", got)
	}
	if got := shortState(sched.Refusal{State: "its " + sched.VMDiskGrowingState, Busy: true}); got != "Linux VM growing its disk" {
		t.Fatalf("one machine: %q", got)
	}
}
