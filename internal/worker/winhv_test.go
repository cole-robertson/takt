package worker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A job's VM on a Windows host is the machine libvirt makes on Linux, from
// the same files: q35 with UEFI on pflash, the overlay on virtio-blk, the
// join disc on SATA, an e1000e on user-mode networking with SSH on
// 127.0.0.1 only, on WHPX.
func TestQEMUCommandLineForAJobVM(t *testing.T) {
	d := winDomain{Name: "takt-winvm-20261201-101500-ab12cd34-r1", Cores: 4, MemMB: 8192,
		Disk: `C:\Users\me\AppData\Local\takt\images\windows\jobs\vm\disk.qcow2`, DiskCache: "unsafe",
		Code: `C:\Program Files\qemu\share\edk2-x86_64-code.fd`, Vars: `C:\vm\vars.fd`,
		CDROMs: []string{`C:\vm-join.iso`}, DiskFirst: true, SSHPort: 50123}
	got := strings.Join(qemuArgs(d), " ")
	for _, want := range []string{
		"-name takt-winvm-20261201-101500-ab12cd34-r1 ",
		"-machine q35 -accel whpx -cpu max,-xsave,-svm,-vmx ",
		"-smp 4,sockets=1,cores=4,threads=1 -m 8192 ",
		`-drive if=pflash,format=raw,unit=0,readonly=on,file=C:\Program Files\qemu\share\edk2-x86_64-code.fd `,
		`-drive if=pflash,format=raw,unit=1,file=C:\vm\vars.fd `,
		`-drive file=C:\Users\me\AppData\Local\takt\images\windows\jobs\vm\disk.qcow2,if=none,id=disk0,format=qcow2,cache=unsafe,discard=unmap -device virtio-blk-pci,drive=disk0,bootindex=1 `,
		`-drive file=C:\vm-join.iso,if=none,id=cd0,media=cdrom,readonly=on,format=raw -device ide-cd,drive=cd0,bus=ide.0 `,
		"-netdev user,id=taktnet,hostfwd=tcp:127.0.0.1:50123-:22 -device e1000e,netdev=taktnet ",
		"-display none",
	} {
		if !strings.Contains(got+" ", want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "bootindex=0") || strings.Contains(got, "hv-") || strings.Contains(got, "kvm") || strings.Contains(got, "irqchip") {
		t.Errorf("a job's VM boots its disk, with no KVM options:\n%s", got)
	}
}

// An install boots its first disc before the disk; a comma in a path is
// doubled, as QEMU's options want; the disk cache defaults to writeback.
func TestQEMUCommandLineForAnInstallAndOddPaths(t *testing.T) {
	d := winDomain{Name: "takt-winbuild-1", Cores: 2, MemMB: 4096, Disk: `D:\a,b\disk.qcow2`, Code: "c.fd", Vars: "v.fd",
		CDROMs: []string{"win.iso", "virtio.iso"}, SSHPort: 2222}
	args := qemuArgs(d)
	got := strings.Join(args, " ")
	for _, want := range []string{
		`file=D:\a,,b\disk.qcow2,if=none,id=disk0,format=qcow2,cache=writeback,`,
		"virtio-blk-pci,drive=disk0,bootindex=2",
		"ide-cd,drive=cd0,bus=ide.0,bootindex=0",
		"ide-cd,drive=cd1,bus=ide.1 ",
	} {
		if !strings.Contains(got+" ", want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if i := slices.Index(args, "-accel"); i < 0 || args[i+1] != "whpx" || args[i+3] != "max,-xsave,-svm,-vmx" {
		t.Errorf("accelerator: %v", args)
	}
}

// What a Windows host lacks, in the order to fix it, with the fix: the
// firmware, the Hypervisor Platform (an administrator's one line and a
// restart), then QEMU (no administrator with Scoop).
func TestWHPXHostProblems(t *testing.T) {
	ready := whpxHost{QEMU: `C:\Program Files\qemu\qemu-system-x86_64.exe`, QEMUImg: `C:\Program Files\qemu\qemu-img.exe`,
		Code: "code.fd", Vars: "vars.fd", QEMUWHPX: true, Platform: true, Hypervisor: true, Winget: true}
	for _, c := range []struct {
		name          string
		change        func(*whpxHost)
		missing, fix  string
		fixHasEnabler bool
	}{
		{"ready", func(*whpxHost) {}, "", "", false},
		{"feature off", func(h *whpxHost) { h.Platform, h.Hypervisor, h.Known, h.FirmwareVirt = false, false, true, true },
			"the Windows Hypervisor Platform is off", whpxEnableFix, true},
		{"feature off, memory integrity's hypervisor on", func(h *whpxHost) {
			h.Platform, h.Hypervisor, h.Known, h.OtherHypervisor = false, false, true, true
		}, "the Windows Hypervisor Platform is off", whpxEnableFix, true},
		{"feature on, not restarted", func(h *whpxHost) { h.Hypervisor, h.Known, h.FirmwareVirt = false, true, true },
			"the Windows Hypervisor Platform is on but its hypervisor isn't running", whpxRestartFix, false},
		{"firmware off", func(h *whpxHost) { h.Platform, h.Hypervisor, h.Known = false, false, true },
			"virtualization is off in the firmware; the Windows Hypervisor Platform is off", firmwareFix + ", then " + whpxEnableFix, true},
		{"firmware off, feature on", func(h *whpxHost) { h.Hypervisor, h.Known = false, true },
			"virtualization is off in the firmware", firmwareFix, false},
		{"can't tell the firmware", func(h *whpxHost) { h.Platform, h.Hypervisor = false, false },
			"the Windows Hypervisor Platform is off", whpxEnableFix, true},
		{"no QEMU, winget", func(h *whpxHost) { h.QEMU = "" }, "QEMU for Windows isn't installed", qemuWingetFix, false},
		{"no QEMU, Scoop", func(h *whpxHost) { h.QEMU, h.Scoop = "", true }, "QEMU for Windows isn't installed", qemuScoopFix, false},
		{"no QEMU, nothing to install it with", func(h *whpxHost) { h.QEMU, h.Winget = "", false }, "QEMU for Windows isn't installed", qemuSiteFix, false},
		{"both", func(h *whpxHost) {
			h.Platform, h.Hypervisor, h.QEMU, h.Known, h.FirmwareVirt = false, false, "", true, true
		},
			"the Windows Hypervisor Platform is off; QEMU for Windows isn't installed", whpxEnableFix + ", then " + qemuWingetFix, true},
		{"no qemu-img", func(h *whpxHost) { h.QEMUImg = "" }, `qemu-img.exe isn't next to C:\Program Files\qemu\qemu-system-x86_64.exe`, "install QEMU for Windows again", false},
		{"no firmware", func(h *whpxHost) { h.Vars = "" }, "QEMU's UEFI firmware", "install QEMU for Windows again", false},
		{"no WHPX in QEMU", func(h *whpxHost) { h.QEMUWHPX = false }, `C:\Program Files\qemu\qemu-system-x86_64.exe can't use the Windows Hypervisor Platform (no whpx accelerator)`, qemuSiteFix, false},
	} {
		h := ready
		c.change(&h)
		missing, fix := h.problem()
		if !strings.HasPrefix(missing, c.missing) || fix != c.fix || (c.missing == "") != (missing == "") {
			t.Errorf("%s: %q, fix %q", c.name, missing, fix)
		}
		if strings.Contains(fix, "Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All") != c.fixHasEnabler {
			t.Errorf("%s: the enabling line: %q", c.name, fix)
		}
		if strings.Contains(missing+fix, "\u2014") {
			t.Errorf("%s: an em dash", c.name)
		}
	}
}

func TestWHPXDetectionParsing(t *testing.T) {
	accels := qemuAccelerators("Accelerators supported in QEMU binary:\r\ntcg\r\nwhpx\r\n")
	if !slices.Equal(accels, []string{"tcg", "whpx"}) {
		t.Errorf("accelerators: %q", accels)
	}
	if a := qemuAccelerators("Accelerators supported in QEMU binary:\ntcg\n"); slices.Contains(a, "whpx") {
		t.Errorf("no whpx: %q", a)
	}
	for _, c := range []struct {
		out        string
		hv, fw, ok bool
	}{
		{"True|True\r\n", true, true, true},
		{"False|True\r\n", false, true, true},
		{"False|False", false, false, true},
		{"warning: something\r\nTrue|False\r\n", true, false, true},
		{"|", false, false, false},
		{"", false, false, false},
	} {
		hv, fw, ok := parseVirtFlags(c.out)
		if hv != c.hv || fw != c.fw || ok != c.ok {
			t.Errorf("%q: %v %v %v", c.out, hv, fw, ok)
		}
	}

	env := map[string]string{`ProgramFiles`: `C:\Program Files`, "LOCALAPPDATA": `C:\Users\me\AppData\Local`, "USERPROFILE": `C:\Users\me`, "SCOOP": `D:\scoop`}
	cands := qemuCandidates(func(k string) string { return env[k] })
	for _, want := range []string{
		filepath.Join(`C:\Program Files`, "qemu", "qemu-system-x86_64.exe"),
		filepath.Join(`C:\Users\me\AppData\Local`, "Programs", "qemu", "qemu-system-x86_64.exe"),
		filepath.Join(`D:\scoop`, "apps", "qemu", "current", "qemu-system-x86_64.exe"),
		filepath.Join(`C:\Users\me`, "scoop", "apps", "qemu", "current", "qemu-system-x86_64.exe"),
	} {
		if !slices.Contains(cands, want) {
			t.Errorf("candidates lack %q: %q", want, cands)
		}
	}
	if cands[0] != filepath.Join(`C:\Program Files`, "qemu", "qemu-system-x86_64.exe") {
		t.Errorf("the installer's place first: %q", cands)
	}
	fw := qemuFirmwareCandidates(filepath.Join("q", "bin"))
	if fw[0][0] != filepath.Join("q", "bin", "share", "edk2-x86_64-code.fd") || fw[1][1] != filepath.Join("q", "share", "qemu", "edk2-i386-vars.fd") {
		t.Errorf("firmware: %q", fw)
	}
}

// Windows names the current image with a file (a symlink needs an
// administrator there); either way it is found.
func TestCurrentImageNamedByAFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "images", "20261201-101500"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current"), []byte("images/20261201-101500\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := currentImageDir(dir)
	if err != nil || got != filepath.Join(dir, "images", "20261201-101500") {
		t.Fatalf("%q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current"), []byte("../elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := currentImageDir(dir); err == nil {
		t.Fatal("followed a path out of the image directory")
	}
	if err := os.Remove(filepath.Join(dir, "current")); err != nil {
		t.Fatal(err)
	}
	if err := pointCurrent(dir, "20261201-101500"); err != nil {
		t.Fatal(err)
	}
	if got, err := currentImageDir(dir); err != nil || filepath.Base(got) != "20261201-101500" {
		t.Fatalf("%q %v", got, err)
	}
}

// On a Windows host, a job runs in a VM when its project declares its
// Windows needs or it asks for windows-vm; else natively.
func TestWhichJobsAWindowsHostRunsInVMs(t *testing.T) {
	for _, c := range []struct {
		req ExecRequest
		vm  bool
	}{
		{ExecRequest{Features: []string{"windows"}}, false},
		{ExecRequest{Features: []string{"windows-native"}}, false},
		{ExecRequest{Features: []string{"windows-vm"}}, true},
		{ExecRequest{Features: []string{"windows"}, WindowsSetup: "winget install ruby"}, true},
		{ExecRequest{Features: []string{"windows"}, WindowsEnv: []string{"A=b"}}, true},
	} {
		if inWindowsVM(c.req) != c.vm {
			t.Errorf("%+v: %v", c.req, !c.vm)
		}
	}
}
