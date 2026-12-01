package coord

import (
	"testing"

	"takt.now/takt/internal/model"
)

// A Windows machine whose setup installed what its VMs need gets its
// Windows VMs and Linux VM on by default, as a Mac does, once it can run
// them: not while a restart or the firmware stands in the way. One joined
// before (or without) that setup keeps them off until someone turns them on.
func TestWindowsVMsDefaultOnAfterTheirSetup(t *testing.T) {
	lacking := model.Machine{Name: "pc", OS: "windows", Arch: "amd64", VMsByDefault: true,
		WindowsVMHost: &model.HostCheck{Missing: "the Windows Hypervisor Platform is on but its hypervisor isn't running"}}
	if migrateWindowsVMs(&lacking) || lacking.WindowsVMs != nil {
		t.Fatalf("decided while it can't run them: %v", lacking.WindowsVMs)
	}
	ready := lacking
	ready.WindowsVMHost = &model.HostCheck{}
	if !migrateWindowsVMs(&ready) || !ready.WindowsVMsOn() {
		t.Fatalf("Windows VMs %v once it can run them", ready.WindowsVMs)
	}
	if !ready.LinuxVMOn() {
		t.Fatal("its Linux VM is off by default")
	}

	old := model.Machine{Name: "laptop", OS: "windows", Arch: "amd64", WindowsVMHost: &model.HostCheck{}}
	if !migrateWindowsVMs(&old) || old.WindowsVMsOn() || old.LinuxVMOn() {
		t.Fatalf("a Windows machine without the setup: Windows VMs %v, Linux VM %v", old.WindowsVMs, old.LinuxVMOn())
	}
}
