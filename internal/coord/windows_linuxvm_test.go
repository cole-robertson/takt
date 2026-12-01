package coord

import (
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

const testWSLFix = "wsl --install --no-distribution (in PowerShell or cmd as administrator, once; it also turns the Virtual Machine Platform on), then restart Windows"

// A Windows machine's Linux VM (WSL 2) is a setting like a Mac's, off
// until someone turns it on, and only once WSL 2 works there: until then
// turning it on says what is missing and the fix to run once.
func TestWindowsLinuxVMSetting(t *testing.T) {
	c, sent := capFleet(t)
	pc := model.Machine{Name: "pc", OS: "windows", Arch: "amd64", Link: true, Online: true, Features: []string{"windows", "amd64", "git"},
		LinuxVMHost: &model.HostCheck{Missing: "WSL isn't installed", Fix: testWSLFix}}
	if err := c.store.UpsertMachine(pc); err != nil {
		t.Fatal(err)
	}
	if pc.LinuxVMOn() {
		t.Fatal("a Windows machine's Linux VM is on before anyone turned it on")
	}
	err := c.SetCapabilityFrom("pc", "linux_vm", true, "the CLI or MCP")
	if err == nil || err.Error() != "pc can't run the Linux VM for containers yet: WSL isn't installed. Do this once on it: "+testWSLFix {
		t.Fatalf("%v", err)
	}

	// WSL 2 works: on, and a probe's Docker and Linux stay; off, they go.
	pc.LinuxVMHost = &model.HostCheck{}
	pc.Features = append(pc.Features, "linux-vm", "linux", "docker")
	pc.Docker = &model.DockerEngine{Platform: "linux/amd64", CPUs: 8, MemMB: 8192, Compose: true}
	if err := c.store.UpsertMachine(pc); err != nil {
		t.Fatal(err)
	}
	if err := c.SetCapabilityFrom("pc", "linux_vm", true, ""); err != nil {
		t.Fatal(err)
	}
	got, _, _ := c.store.GetMachine("pc")
	if !got.LinuxVMOn() || got.Docker == nil || !got.HasFeature("docker") || !got.HasFeature("linux") {
		t.Fatalf("on: %v %+v", got.Features, got.Docker)
	}
	if caps := sent("pc"); caps.LinuxVM == nil || !*caps.LinuxVM {
		t.Fatalf("pc's worker was told %+v", caps)
	}
	if err := c.SetCapabilityFrom("pc", "linux_vm", false, ""); err != nil {
		t.Fatal(err)
	}
	got, _, _ = c.store.GetMachine("pc")
	if got.Docker != nil || got.HasFeature("docker") || got.HasFeature("linux") || got.HasFeature("linux-vm") || !got.HasFeature("windows") {
		t.Fatalf("off: %v %+v", got.Features, got.Docker)
	}

	// Never decided, a probe advertising the VM (a worker told on by hand)
	// is masked: Windows is off by default.
	fresh := model.Machine{Name: "new", OS: "windows", Arch: "amd64", Features: []string{"windows", "linux-vm", "linux", "docker"}, Docker: &model.DockerEngine{}}
	settleCapabilities(&fresh)
	if fresh.Docker != nil || fresh.HasFeature("docker") || fresh.HasFeature("linux") {
		t.Fatalf("undecided: %v", fresh.Features)
	}
}

// What the machine's settings say about it, from what its worker found.
func TestWindowsLinuxVMCapabilityTexts(t *testing.T) {
	for _, tc := range []struct {
		m           model.Machine
		whyNot, fix string
	}{
		{model.Machine{OS: "windows", Arch: "amd64"}, "its worker is too old to run a Linux VM on Windows (update it)", ""},
		{model.Machine{OS: "windows", Arch: "amd64", LinuxVMHost: &model.HostCheck{Missing: "WSL isn't installed", Fix: testWSLFix}}, "WSL isn't installed", testWSLFix},
		{model.Machine{OS: "windows", Arch: "arm64", LinuxVMHost: &model.HostCheck{}}, "", ""},
		{model.Machine{OS: "linux", Arch: "amd64"}, "only on a Mac or a Windows machine (this machine runs containers itself)", ""},
		{model.Machine{OS: "darwin", Arch: "amd64"}, "needs a Mac with Apple silicon", ""},
	} {
		if got := tc.m.CapabilityWhyNot("linux_vm"); got != tc.whyNot {
			t.Errorf("%s/%s why not: %q", tc.m.OS, tc.m.Arch, got)
		}
		if got := tc.m.CapabilityFix("linux_vm"); got != tc.fix {
			t.Errorf("%s/%s fix: %q", tc.m.OS, tc.m.Arch, got)
		}
	}
}

// takt capabilities names a Windows machine as a place for container jobs:
// through its setting when WSL 2 works there, through the fix first when
// it doesn't.
func TestFleetCapabilitiesOfferAWindowsMachinesLinuxVM(t *testing.T) {
	ready := model.Machine{Name: "pc", OS: "windows", Arch: "amd64", Link: true, Online: true, Cores: 8, MemTotalMB: 16384,
		Features: []string{"windows", "amd64", "git"}, LinuxVMHost: &model.HostCheck{}}
	needsWSL := ready
	needsWSL.Name = "pc2"
	needsWSL.LinuxVMHost = &model.HostCheck{Missing: "WSL isn't installed", Fix: testWSLFix}
	on := true
	running := ready
	running.Name, running.LinuxVM = "pc3", &on
	running.Features = append(running.Features, "linux-vm", "linux", "docker")
	running.Docker = &model.DockerEngine{Platform: "linux/amd64", CPUs: 4, MemMB: 8192}
	fc := Capabilities([]model.Machine{ready, needsWSL, running})

	for _, name := range []string{"any", "linux", "docker"} {
		c := capNamed(t, fc, name)
		if availableNames(c) != "pc3" {
			t.Errorf("%s runs now on %q", name, availableNames(c))
		}
		r := routeOn(c, "pc")
		if r == nil || r.Setting != "linux_vm" || r.Command != "takt machine set pc --linux-vm on" || r.Reason != "its Linux VM for containers is off" {
			t.Errorf("%s on pc: %+v", name, r)
		}
		r = routeOn(c, "pc2")
		if r == nil || !r.AskUser || r.Setting != "" || r.Reason != "can't run the Linux VM for containers yet: WSL isn't installed" ||
			r.Command != testWSLFix+", then takt machine set pc2 --linux-vm on" {
			t.Errorf("%s on pc2: %+v", name, r)
		}
	}
	if any := Capabilities([]model.Machine{running}).Any; any.MaxCores != 4 || any.MaxMemMB != 8192 {
		t.Errorf("a container job on Windows gets the VM's size at most: %d cores, %d MB", any.MaxCores, any.MaxMemMB)
	}
	// Windows jobs still run on all three, natively.
	if w := capNamed(t, fc, "windows"); availableNames(w) != "pc,pc2,pc3" {
		t.Errorf("windows: %q", availableNames(w))
	}
	if strings.Contains(FormatCapabilities(fc), "\u2014") {
		t.Error("no em dashes in what people read")
	}
}
