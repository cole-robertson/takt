package sched

import (
	"slices"
	"strconv"
	"strings"

	"takt.now/takt/internal/model"
)

// WindowsVMsOff is why a Windows job waits when no machine has Windows VMs on.
const WindowsVMsOff = "needs windows: no machine has Windows VMs on (turn them on in a machine's ⋯ menu on the dashboard, or with takt machine set <machine> --windows on)"

// WindowsNative is what a job asks for to run natively on a Windows machine
// of the fleet, never in a VM: a placement rule rather than a feature any
// machine advertises.
const WindowsNative = "windows-native"

// ImageFailed starts what a host says while its Windows image failed and
// waits for its next try: "failed: <why>; next try in 9 min".
const ImageFailed = "failed: "

// WindowsImageWhy says why m, with Windows VMs on, doesn't run Windows VMs
// yet, from what its worker says about its image: "the Windows image isn't
// ready on laptop: the test VM didn't answer over SSH; next try in 9 min",
// "downloading the Windows image: 3.1 of 9.3 GB". It is "" when its worker
// says nothing.
func WindowsImageWhy(m model.Machine) string {
	if !m.WindowsVMsOn() {
		return ""
	}
	for _, r := range m.Readiness {
		switch {
		case r.What == "Windows VMs":
			return "needs setup for Windows VMs: " + r.Detail
		case r.What != "Windows image":
		case strings.HasPrefix(r.Detail, ImageFailed):
			return "the Windows image isn't ready on " + m.Name + ": " + strings.TrimPrefix(r.Detail, ImageFailed)
		default:
			return r.Detail
		}
	}
	return ""
}

// WaitingForImage starts what a host that can't build the Windows image
// (a Windows host) says while there is none to pull and nobody builds it.
const WaitingForImage = "waiting for the Windows image: "

// WindowsVMsOnlyNote says why a Windows machine doesn't take a job whose
// project declares what its Windows jobs need.
const WindowsVMsOnlyNote = "this project's Windows jobs run in VMs from its own Windows image (takt.yml windows), or ask --feature windows-native"

func asksNative(features []string) bool { return slices.Contains(features, WindowsNative) }

// windowsPlacementRefusal is why m can't take Windows job j, or "": a job
// whose project declares windows.setup or windows.env runs only in a VM
// from that project's image, reproducibly, never on whatever a Windows
// machine happens to have installed (a Windows machine with Windows VMs
// runs it in one); a job that asks for windows-native runs only on a
// Windows machine. Other Windows jobs go to either.
func windowsPlacementRefusal(m model.Machine, j model.Job) string {
	if !IsWindowsVMJob(j) {
		return ""
	}
	native := asksNative(j.Needs.Features)
	switch {
	case native && !NativeWindows(m):
		return "runs Windows jobs in VMs; this job asks for windows-native (a Windows machine)"
	case !native && j.WindowsDeclared() && NativeWindows(m) && !m.HasFeature("windows-vm") && WindowsImageWhy(m) != "":
		return WindowsImageWhy(m) // Windows VMs on, its image not ready yet
	case !native && j.WindowsDeclared() && NativeWindows(m) && !m.HasFeature("windows-vm"):
		return "its own Windows, not a fresh VM for this project's setup (Windows VMs are off); " + WindowsVMsOnlyNote
	case !native && j.WindowsDeclared() && m.HasFeature("windows-vm") && !m.HasFeature(model.WindowsSetupFeature):
		return "its worker is older than the coordinator and can't build this project's Windows image; it takes the job once it updates"
	}
	return ""
}

// wantsWindowsVM says whether Windows job j runs in a VM even on a
// Windows machine: its project declares what its Windows jobs need, or it
// asks for windows-vm.
func wantsWindowsVM(j model.Job) bool {
	return !asksNative(j.Needs.Features) && (j.WindowsDeclared() || slices.Contains(j.Needs.Features, "windows-vm"))
}

// WindowsVMWait is WindowsWait for a job whose project declares nothing
// about Windows.
func WindowsVMWait(machines []model.Machine, features []string) (string, bool) {
	return WindowsWait(machines, model.Job{}, features)
}

// WindowsWait words why Windows job j waits when nothing could run it yet:
// what each KVM host is doing about Windows VMs ("needs windows: workstation
// is building its Windows image (34%)"), from the notes its worker reports,
// or that no Windows machine joined for a windows-native job. ok is false
// when the job doesn't ask for Windows, or a machine that may run it is
// there, so the reason lies elsewhere.
//
// Windows VMs are a setting of each machine, off unless someone turns them
// on, so a job that needs one when no machine has them on says how.
func WindowsWait(machines []model.Machine, j model.Job, features []string) (string, bool) {
	asks := false
	for _, f := range features {
		asks = asks || f == "windows" || f == "windows-vm" || f == WindowsNative
	}
	if !asks {
		return "", false
	}
	if asksNative(features) {
		for _, m := range machines {
			if NativeWindows(m) {
				return "", false
			}
		}
		return "needs windows-native: no Windows machine joined the fleet (takt join-command --windows prints how)", true
	}
	vmOnly := j.WindowsDeclared() || slices.Contains(features, "windows-vm")
	for _, m := range machines {
		if m.HasFeature("windows-vm") || (!vmOnly && NativeWindows(m)) {
			return "", false // the usual reasons say why it waits for them
		}
	}
	if !slices.ContainsFunc(machines, model.Machine.WindowsVMsOn) {
		why := WindowsVMsOff
		if blocked := windowsVMBlockers(machines); blocked != "" {
			asked := "windows"
			if slices.Contains(features, "windows-vm") {
				asked = "windows-vm"
			}
			why = "needs " + asked + ": " + blocked
		}
		var natives []string
		for _, m := range machines {
			if NativeWindows(m) {
				natives = append(natives, m.Name)
			}
		}
		switch {
		case !vmOnly || len(natives) == 0:
		case j.WindowsDeclared():
			why += "; " + WindowsVMsOnlyNote
		default:
			// It asked for a VM: a Windows machine runs it itself when it
			// asks for windows instead.
			why += "; or ask --feature windows to run it on " + strings.Join(natives, " or ") + " itself"
		}
		return why, true
	}
	var building, other []string
	for _, m := range machines {
		if !m.Online || m.EphemeralJob != "" || !m.WindowsVMsOn() {
			continue
		}
		for _, r := range m.Readiness {
			switch {
			case r.What == "Windows VMs":
				other = append(other, m.Name+" needs setup for Windows VMs (see the note on "+m.Name+")")
			case r.What == "Windows image" && strings.HasPrefix(r.Detail, ImageFailed):
				other = append(other, WindowsImageWhy(m))
			case r.What == "Windows image" && strings.HasPrefix(r.Detail, WaitingForImage):
				other = append(other, m.Name+" is "+r.Detail) // a host that can't build it, with nothing to pull
			case r.What != "Windows image", strings.HasPrefix(r.Detail, "waiting for "):
				// Not about the image, or a host waiting on another's build.
			case strings.Contains(r.Detail, "build failed"):
				other = append(other, m.Name+"'s Windows image build failed (see the note on "+m.Name+")")
			case strings.HasPrefix(r.Detail, "needs "):
				other = append(other, m.Name+" needs more free disk for its Windows image (see the note on "+m.Name+")")
			case r.Percent > 0:
				building = append(building, m.Name+" is building its Windows image ("+strconv.Itoa(r.Percent)+"%)")
			default:
				detail, _, _ := strings.Cut(r.Detail, ";")
				building = append(building, m.Name+" is building its Windows image ("+detail+")")
			}
		}
	}
	if all := append(building, other...); len(all) > 0 {
		return "needs windows: " + strings.Join(all, " · "), true
	}
	return "needs windows: no machine runs Windows VMs (an x86_64 machine does once it has what its note says: libvirt on Linux with KVM, QEMU and the Hypervisor Platform on Windows)", true
}

// windowsVMBlockers names the machines that could run Windows VMs once
// someone does something on them first, and what ("takt-win can't run
// Windows VMs yet: QEMU for Windows isn't installed (install QEMU ...,
// then takt machine set takt-win --windows on)"), as takt capabilities
// says. It is "" while a machine needs only the setting turned on, which
// WindowsVMsOff says how to do.
func windowsVMBlockers(machines []model.Machine) string {
	var out []string
	for _, m := range machines {
		if m.EphemeralJob != "" {
			continue
		}
		why := m.WindowsVMsWhyNot()
		if why == "" {
			return ""
		}
		fix := m.CapabilityFix("windows_vms")
		if fix == "" {
			continue // nothing anyone can do (no KVM, say)
		}
		out = append(out, m.Name+" can't run Windows VMs yet: "+why+" ("+fix+", then takt machine set "+m.Name+" --windows on)")
	}
	return strings.Join(out, " · ")
}

// NativeWindows says whether m is a Windows machine that joined the fleet
// itself (not a Windows job's own VM): it runs Windows jobs natively.
func NativeWindows(m model.Machine) bool {
	return m.OS == "windows" && m.EphemeralJob == ""
}

// InWindowsVM says whether j runs in a fresh Windows VM on m: a Windows
// job on a KVM host, or on a Windows machine with Windows VMs one whose
// project declares its Windows needs or that asks for windows-vm, rather
// than natively.
func InWindowsVM(m model.Machine, j model.Job) bool {
	if !IsWindowsVMJob(j) {
		return false
	}
	if !NativeWindows(m) {
		return true
	}
	return m.HasFeature("windows-vm") && wantsWindowsVM(j)
}

// wslGPUJob says whether container job j wants a GPU, which a Windows
// machine's GPU features (Windows' own) don't give its WSL 2 distro.
func wslGPUJob(j model.Job, n model.Needs) bool {
	return j.Container != nil && (j.Container.GPU || slices.ContainsFunc(n.Features, model.IsGPUCapability))
}

// windowsLinuxVMState is why Windows machine m, with no Linux VM running,
// waits to take a container job, with what to do: what it lacks for WSL 2
// and the command that fixes it (takt doctor's), that its Linux VM is off,
// or that it is getting ready.
func windowsLinuxVMState(m model.Machine) string {
	const base = "a Windows machine runs container jobs only in its Linux VM (WSL 2)"
	turnOn := "takt machine set " + m.Name + " --linux-vm on"
	if why := m.CapabilityWhyNot("linux_vm"); why != "" {
		s := base + ", which can't run yet: " + why
		if fix := m.CapabilityFix("linux_vm"); fix != "" {
			s += "; " + fix
			if !m.LinuxVMOn() {
				s += ", then " + turnOn
			}
		}
		return s
	}
	if !m.LinuxVMOn() {
		return base + ", which is off (" + turnOn + ")"
	}
	for _, r := range m.Readiness {
		switch {
		case r.What != "Linux VM" || !r.Blocking || r.Detail == "":
		case strings.HasPrefix(r.Detail, model.SetupFailed):
			return base + ", which " + r.Detail
		default:
			return base + ", which is getting ready (" + r.Detail + ")"
		}
	}
	return base + ", which is getting ready"
}

// nativeWindowsRefusal is why a Windows machine can't take j, or "". It
// runs Windows jobs (a job without --feature windows expects a Unix shell
// and tools), and container jobs in its Linux VM (WSL 2) when that is on,
// and receives either's code with Git for Windows.
func nativeWindowsRefusal(m model.Machine, j model.Job) string {
	if !NativeWindows(m) {
		return ""
	}
	if j.Container == nil && slices.Contains(j.Needs.Features, "linux") {
		return "a Windows machine; only container jobs run on Linux there, in its Linux VM"
	}
	if j.Here {
		return ""
	}
	if j.Container != nil {
		if wslGPUJob(j, j.Needs) {
			return "its Linux VM (WSL 2) gives containers no GPU; its GPUs serve Windows jobs"
		}
		if !m.HasFeature("git") {
			return "needs Git for Windows to receive jobs' code (see the note on " + m.Name + ")"
		}
		return ""
	}
	if !IsWindowsVMJob(j) {
		return "a Windows machine; it runs Windows jobs (--feature windows), and container jobs once its Linux VM is on"
	}
	if !m.HasFeature("git") && !InWindowsVM(m, j) { // a VM's worker gets its checkout from the coordinator
		return "needs Git for Windows to check jobs out (see the note on " + m.Name + ")"
	}
	return ""
}
