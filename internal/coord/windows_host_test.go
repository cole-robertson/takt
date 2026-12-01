package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// A Windows host only pulls the Windows image: it never gets the build
// lease, waits for a KVM host's build (saying whose), and pulls once the
// registry has it.
func TestAWindowsHostOnlyPullsTheImage(t *testing.T) {
	c := leaseCoordinator(t)
	on := true
	if err := c.store.UpsertMachine(model.Machine{Name: "winlaptop", OS: "windows", Arch: "amd64", Link: true, Online: true, WindowsVMs: &on}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ask := func(from string, pullOnly bool) worker.WinLeaseReply {
		return c.windowsImageLease(from, worker.WinLeaseRequest{Op: "ask", Arch: "amd64", Format: 2, PullOnly: pullOnly}, now)
	}
	if r := ask("winlaptop", true); r.Action != "wait" || r.Holder != "" || !strings.Contains(r.Why, "no Linux host with KVM") {
		t.Fatalf("nobody builds: %+v", r)
	}
	if r := ask("gpubox", false); r.Action != "build" {
		t.Fatalf("the Windows host took the lease: %+v", r)
	}
	c.windowsImageLease("gpubox", worker.WinLeaseRequest{Op: "progress", Arch: "amd64", Format: 2, Detail: "installing Windows", Percent: 40}, now)
	if r := ask("winlaptop", true); r.Action != "wait" || r.Holder != "gpubox" || r.Percent != 40 {
		t.Fatalf("waits for gpubox: %+v", r)
	}
	if err := writeTag(c.registry.Dir, worker.WinImageRepo, worker.WinImageTag(2, "amd64")); err != nil {
		t.Fatal(err)
	}
	if r := ask("winlaptop", true); r.Action != "pull" || r.Tag != "f2-amd64" {
		t.Fatalf("pull: %+v", r)
	}
	// One that lacks the Hypervisor Platform can't have them turned on yet,
	// and says what to do.
	if err := c.store.UpsertMachine(model.Machine{Name: "winnew", OS: "windows", Arch: "amd64", Link: true, Online: true,
		WindowsVMHost: &model.HostCheck{Missing: "the Windows Hypervisor Platform is off", Fix: "Enable-WindowsOptionalFeature"}}); err != nil {
		t.Fatal(err)
	}
	err := c.SetCapabilityFrom("winnew", "windows_vms", true, "")
	if err == nil || err.Error() != "winnew can't run Windows VMs yet: the Windows Hypervisor Platform is off. Do this once on it: Enable-WindowsOptionalFeature" {
		t.Fatalf("%v", err)
	}

	// Without a registry to share it through, it can't get one at all.
	c.registry = nil
	if r := ask("winlaptop", true); r.Action != "wait" || !strings.Contains(r.Why, "a Windows host can't build it") {
		t.Fatalf("no registry: %+v", r)
	}
}

// A Windows machine's Windows VMs: what its worker says is missing is why
// it can't have them yet, with the fix, on its settings and in takt
// capabilities; once nothing is, they can go on; off, the machine still
// runs its Windows jobs natively but advertises no windows-vm.
func TestWindowsVMsOnAWindowsHost(t *testing.T) {
	const fix = "Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All (in PowerShell as administrator), then restart Windows"
	laptop := model.Machine{Name: "winlaptop", OS: "windows", Arch: "amd64", Link: true, Online: true, Cores: 8, MemTotalMB: 16384,
		Features:      []string{"windows", "amd64", "git"},
		WindowsVMHost: &model.HostCheck{Missing: "the Windows Hypervisor Platform is off", Fix: fix}}

	if why := laptop.CapabilityWhyNot("windows_vms"); why != "the Windows Hypervisor Platform is off" {
		t.Fatalf("why not: %q", why)
	}
	if laptop.CapabilityFix("windows_vms") != fix {
		t.Fatalf("fix: %q", laptop.CapabilityFix("windows_vms"))
	}
	caps := laptop.Capabilities()
	if caps[0].Key != "windows_vms" || caps[0].On || caps[0].Fix != fix {
		t.Fatalf("%+v", caps[0])
	}
	if old := (model.Machine{OS: "windows", Arch: "amd64"}); !strings.Contains(old.WindowsVMsWhyNot(), "too old") || old.CapabilityFix("windows_vms") != "" {
		t.Fatalf("an old worker: %q", old.WindowsVMsWhyNot())
	}
	if arm := (model.Machine{OS: "windows", Arch: "arm64", WindowsVMHost: &model.HostCheck{}}); arm.WindowsVMsWhyNot() != "needs an x86_64 machine" {
		t.Fatalf("arm64: %q", arm.WindowsVMsWhyNot())
	}

	fc := Capabilities([]model.Machine{laptop})
	vm := capNamed(t, fc, "windows-vm")
	r := routeOn(vm, "winlaptop")
	if r == nil || !r.AskUser || r.Setting != "" || r.Reason != "can't run Windows VMs yet: the Windows Hypervisor Platform is off" ||
		r.Command != fix+", then takt machine set winlaptop --windows on" {
		t.Fatalf("windows-vm route: %+v", r)
	}
	if availableNames(capNamed(t, fc, "windows")) != "winlaptop" {
		t.Fatal("its native Windows jobs")
	}
	if out := FormatCapabilities(fc); !strings.Contains(out, "possible:  winlaptop: can't run Windows VMs yet: the Windows Hypervisor Platform is off; run Enable-WindowsOptionalFeature") {
		t.Fatalf("table:\n%s", out)
	}

	// Ready: the setting can go on, and with the image it takes VM jobs.
	laptop.WindowsVMHost = &model.HostCheck{}
	if why := laptop.WindowsVMsWhyNot(); why != "" {
		t.Fatalf("ready: %q", why)
	}
	if r := routeOn(capNamed(t, Capabilities([]model.Machine{laptop}), "windows-vm"), "winlaptop"); r == nil || r.Setting != "windows" || r.Command != "takt machine set winlaptop --windows on" {
		t.Fatalf("off: %+v", r)
	}
	on, off := true, false
	laptop.WindowsVMs = &on
	laptop.Features = append(laptop.Features, "windows-vm")
	if maskCapabilities(&laptop) || !laptop.HasFeature("windows-vm") {
		t.Fatal("masked though on")
	}
	if got := availableNames(capNamed(t, Capabilities([]model.Machine{laptop}), "windows-vm")); got != "winlaptop" {
		t.Fatalf("windows-vm runs on %q", got)
	}
	laptop.WindowsVMs = &off
	if !maskCapabilities(&laptop) || laptop.HasFeature("windows-vm") || !laptop.HasFeature("windows") {
		t.Fatalf("off: %v", laptop.Features)
	}
}
