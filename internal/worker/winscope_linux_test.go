package worker

import (
	"reflect"
	"testing"
)

// A VM's QEMU goes into a scope of its own in takt-jobs.slice, capped at
// the guest's memory plus QEMU's overhead, wherever libvirt's daemon runs.
func TestVMScopeAdoptsQEMUIntoTheJobsSlice(t *testing.T) {
	got := vmScopeArgs("takt-vm-takt-win-x-r1.scope", 4242, 4096+vmOverheadMB, false)
	want := []string{"--user", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager", "StartTransientUnit", "ssa(sv)a(sa(sv))",
		"takt-vm-takt-win-x-r1.scope", "fail", "4",
		"PIDs", "au", "1", "4242",
		"Slice", "s", "takt-jobs.slice",
		"MemoryMax", "t", "5368709120",
		"Description", "s", "Takt Windows VM takt-vm-takt-win-x-r1",
		"0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}
