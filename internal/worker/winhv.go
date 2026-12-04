package worker

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// A host runs its Windows VMs through a hypervisor of its own: libvirt's
// session on KVM on Linux (winhv_unix.go), or QEMU on the Windows Hypervisor
// Platform (WHPX) on Windows (winhv_windows.go), where Windows 11 Home has
// neither Hyper-V's manager nor libvirt. Both boot the same image and
// overlay files (qcow2), with the same user-mode networking: the guest's
// SSH forwarded to a port on 127.0.0.1, and outbound traffic through QEMU.

// winHypervisor runs this host's Windows VMs; tests replace winHV.
type winHypervisor interface {
	// Start boots d; dir is the VM's own directory (its definition, its log).
	Start(ctx context.Context, d winDomain, dir string) error
	// Destroy stops a VM at once, whatever its state.
	Destroy(ctx context.Context, name string) error
	// List names the VMs running now.
	List(ctx context.Context) ([]string, error)
	// SendKey presses key in a VM (the install disc's boot prompt).
	SendKey(ctx context.Context, name, key string) error
	// Usable says whether its tools are here: without them, the reapers
	// touch nothing.
	Usable() bool
	// LogHint says where a VM's log is.
	LogHint(name string) string
}

// qemuImgCmd is qemu-img with args, with no console window on Windows
// (the worker there has none, so each command would open one).
func qemuImgCmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, qemuImg(), args...)
	hideConsole(cmd)
	return cmd
}

// qemuArgs is QEMU's command line for d on the Windows Hypervisor Platform:
// the machine libvirt makes of winDomain.XML on Linux, so the image installed
// there boots here unchanged. q35 with UEFI from pflash, the disk on
// virtio-blk (the image has its driver), discs on SATA, an e1000e NIC on
// user-mode networking with the guest's SSH forwarded to 127.0.0.1 only, the
// clock in UTC, no display. Hyper-V's enlightenments are KVM's: under WHPX
// the hypervisor gives Windows its own.
//
// Measured on an AMD Ryzen AI 9 HX 370 under Windows 11 Home with QEMU
// 11.1: the interrupt controller stays WHPX's own (with kernel-irqchip=off
// Windows hung at its boot spinner), and the CPU is QEMU's max model without
// XSAVE, SVM and VMX. QEMU's default model lacks the SSE4.2 and POPCNT
// Windows 11 24H2 needs, and its SVM bit made the boot loader fault ("WHPX:
// Unexpected VP exit code 4"); with XSAVE, QEMU can't read the guest's
// extended state back from WHPX ("failed to get xsave state"), and its
// models with XSAVE stop the VM. Without XSAVE the guest has no AVX. The
// virtualization extensions go as WHPX doesn't nest. Windows then answers
// over SSH in about 40 seconds.
func qemuArgs(d winDomain) []string {
	cache := d.DiskCache
	if cache == "" {
		cache = "writeback"
	}
	diskBoot := 1
	if len(d.CDROMs) > 0 && !d.DiskFirst {
		diskBoot = 2 // the install disc boots first
	}
	args := []string{
		"-name", qemuOpt(d.Name),
		"-nodefaults", "-no-user-config",
		"-machine", "q35",
		"-accel", "whpx",
		"-cpu", qemuCPU,
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", d.Cores, d.Cores),
		"-m", strconv.Itoa(d.MemMB),
		"-drive", "if=pflash,format=raw,unit=0,readonly=on,file=" + qemuOpt(d.Code),
		"-drive", "if=pflash,format=raw,unit=1,file=" + qemuOpt(d.Vars),
		"-rtc", "base=utc,driftfix=slew",
		"-drive", "file=" + qemuOpt(d.Disk) + ",if=none,id=disk0,format=qcow2,cache=" + cache + ",discard=unmap",
		"-device", "virtio-blk-pci,drive=disk0,bootindex=" + strconv.Itoa(diskBoot),
	}
	for i, iso := range d.CDROMs {
		dev := fmt.Sprintf("ide-cd,drive=cd%d,bus=ide.%d", i, i)
		if i == 0 && !d.DiskFirst {
			dev += ",bootindex=0"
		}
		args = append(args,
			"-drive", fmt.Sprintf("file=%s,if=none,id=cd%d,media=cdrom,readonly=on,format=raw", qemuOpt(iso), i),
			"-device", dev)
	}
	return append(args,
		"-netdev", fmt.Sprintf("user,id=taktnet,hostfwd=tcp:127.0.0.1:%d-:22", d.SSHPort),
		"-device", "e1000e,netdev=taktnet",
		"-vga", "std",
		"-display", "none",
	)
}

// qemuCPU is the CPU model a Windows host's VMs get (see qemuArgs).
const qemuCPU = "max,-xsave,-svm,-vmx"

// qemuOpt escapes a value inside one of QEMU's comma-separated options.
func qemuOpt(s string) string { return strings.ReplaceAll(s, ",", ",,") }

// whpxHost is what a Windows host has of what Windows VMs need there: QEMU
// for Windows (with qemu-img, its UEFI firmware and its WHPX accelerator),
// and the Windows Hypervisor Platform running, on virtualization the
// firmware turned on.
type whpxHost struct {
	QEMU     string // qemu-system-x86_64.exe, "" when none was found
	QEMUImg  string // qemu-img.exe beside it
	Code     string // its UEFI firmware
	Vars     string // and the template of the firmware's variables
	QEMUWHPX bool   // that QEMU lists whpx among its accelerators

	Platform   bool // WinHvPlatform.dll loads: the Hypervisor Platform feature is on
	Hypervisor bool // its hypervisor runs (WHvCapabilityCodeHypervisorPresent)
	// What Windows says while the hypervisor isn't running: whether some
	// hypervisor runs (memory integrity's), and whether the firmware has
	// virtualization on. Known says it could tell.
	OtherHypervisor, FirmwareVirt, Known bool

	Scoop, Winget bool // installers that can bring QEMU
}

// The commands that fix what a Windows host lacks.
const (
	whpxEnableFix  = "Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All (in PowerShell as administrator), then restart Windows"
	whpxRestartFix = "restart Windows; if it still doesn't run, bcdedit /set hypervisorlaunchtype auto (as administrator), then restart again"
	firmwareFix    = "turn virtualization (Intel VT-x or AMD-V/SVM) on in the firmware settings"
	qemuWingetFix  = "winget install -e --id SoftwareFreedomConservancy.QEMU --source winget (it asks for administrator approval once)"
	qemuScoopFix   = "scoop install qemu"
	qemuSiteFix    = "install QEMU for Windows from https://qemu.weilnetz.de/w64/"
)

// problem says what h lacks for Windows VMs and what fixes it, in the order
// to do it; both are "" when it has everything.
func (h whpxHost) problem() (missing, fix string) {
	var miss, fixes []string
	add := func(m, f string) {
		miss = append(miss, m)
		fixes = append(fixes, f)
	}
	if !h.Hypervisor {
		firmwareOff := h.Known && !h.OtherHypervisor && !h.FirmwareVirt
		if firmwareOff {
			add("virtualization is off in the firmware", firmwareFix)
		}
		switch {
		case !h.Platform:
			add("the Windows Hypervisor Platform is off", whpxEnableFix)
		case !firmwareOff:
			add("the Windows Hypervisor Platform is on but its hypervisor isn't running", whpxRestartFix)
		}
	}
	switch {
	case h.QEMU == "":
		f := qemuSiteFix
		if h.Scoop {
			f = qemuScoopFix
		} else if h.Winget {
			f = qemuWingetFix
		}
		add("QEMU for Windows isn't installed", f)
	case h.QEMUImg == "":
		add("qemu-img.exe isn't next to "+h.QEMU, "install QEMU for Windows again")
	case h.Code == "" || h.Vars == "":
		add("QEMU's UEFI firmware (edk2-x86_64-code.fd and edk2-i386-vars.fd) isn't in "+filepath.Join(filepath.Dir(h.QEMU), "share"), "install QEMU for Windows again")
	case !h.QEMUWHPX:
		add(h.QEMU+" can't use the Windows Hypervisor Platform (no whpx accelerator)", qemuSiteFix)
	}
	return strings.Join(miss, "; "), strings.Join(fixes, ", then ")
}

// qemuCandidates are where QEMU for Windows may be, from the environment
// env reads: its installer's place, Scoop's, MSYS2's, then what PATH finds
// (the caller adds that).
//
// For a system install only a machine's own QEMU counts (its installer's,
// MSYS2's, TAKT_QEMU_DIR): one in a person's profile (Scoop, their
// Programs) is out of the service account's reach, and the administrator
// running the installer would otherwise find their own and install none.
func qemuCandidatesFor(env func(string) string, system bool) []string {
	if !system {
		return qemuCandidates(env)
	}
	machineOnly := func(k string) string {
		switch k {
		case "LOCALAPPDATA", "USERPROFILE", "SCOOP":
			return ""
		}
		return env(k)
	}
	return qemuCandidates(machineOnly)
}

// inAProfile says whether p is in a person's profile (C:\Users\...),
// where a system install's service can't reach it.
func inAProfile(p, usersDir string) bool {
	rel, err := filepath.Rel(usersDir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

func qemuCandidates(env func(string) string) []string {
	const exe = "qemu-system-x86_64.exe"
	var out []string
	add := func(parts ...string) {
		if parts[0] != "" {
			out = append(out, filepath.Join(append(parts, exe)...))
		}
	}
	add(env("TAKT_QEMU_DIR"))
	add(env("ProgramFiles"), "qemu")
	add(env("LOCALAPPDATA"), "Programs", "qemu")
	if s := env("SCOOP"); s != "" {
		add(s, "apps", "qemu", "current")
	}
	add(env("USERPROFILE"), "scoop", "apps", "qemu", "current")
	add(`C:\msys64\ucrt64\bin`)
	add(`C:\msys64\mingw64\bin`)
	return out
}

// qemuFirmwareCandidates are the UEFI firmware and variables template a
// QEMU in dir ships: in share beside it (the installer, Scoop), or in
// share\qemu above its bin (MSYS2).
func qemuFirmwareCandidates(dir string) [][2]string {
	var out [][2]string
	for _, share := range []string{filepath.Join(dir, "share"), filepath.Join(filepath.Dir(dir), "share", "qemu")} {
		out = append(out, [2]string{filepath.Join(share, "edk2-x86_64-code.fd"), filepath.Join(share, "edk2-i386-vars.fd")})
	}
	return out
}

// qemuAccelerators reads `qemu-system-x86_64 -accel help`.
func qemuAccelerators(out string) []string {
	var accels []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.Contains(l, " ") || strings.HasSuffix(l, ":") {
			continue
		}
		accels = append(accels, l)
	}
	return accels
}

// parseVirtFlags reads the HypervisorPresent|VirtualizationFirmwareEnabled
// line PowerShell prints from CIM (winhv_windows.go).
func parseVirtFlags(out string) (hypervisor, firmware, ok bool) {
	for _, l := range strings.Split(out, "\n") {
		a, b, found := strings.Cut(strings.TrimSpace(l), "|")
		if !found {
			continue
		}
		ha, errA := strconv.ParseBool(strings.TrimSpace(a))
		fb, errB := strconv.ParseBool(strings.TrimSpace(b))
		if errA == nil && errB == nil {
			return ha, fb, true
		}
	}
	return false, false, false
}
