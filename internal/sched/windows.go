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

// WindowsVMsOnlyNote says why a Windows machine doesn't take a job whose
// project declares what its Windows jobs need.
const WindowsVMsOnlyNote = "this project's Windows jobs run in VMs from its own Windows image (takt.yml windows), or ask --feature windows-native"

func asksNative(features []string) bool { return slices.Contains(features, WindowsNative) }

// windowsPlacementRefusal is why m can't take Windows job j, or "": a job
// whose project declares windows.setup or windows.env runs only in a VM
// from that project's image, reproducibly, never on whatever a Windows
// machine happens to have installed; a job that asks for windows-native
// runs only on a Windows machine. Other Windows jobs go to either.
func windowsPlacementRefusal(m model.Machine, j model.Job) string {
	if !IsWindowsVMJob(j) {
		return ""
	}
	native := asksNative(j.Needs.Features)
	switch {
	case native && !NativeWindows(m):
		return "runs Windows jobs in VMs; this job asks for windows-native (a Windows machine)"
	case !native && j.WindowsDeclared() && NativeWindows(m):
		return "its own Windows, not a fresh one for this project's setup; " + WindowsVMsOnlyNote
	case !native && j.WindowsDeclared() && m.HasFeature("windows-vm") && !m.HasFeature(model.WindowsSetupFeature):
		return "its worker is older than the coordinator and can't build this project's Windows image; it takes the job once it updates"
	}
	return ""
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
			if NativeWindows(m) && m.Link {
				return "", false
			}
		}
		return "needs windows-native: no Windows machine joined the fleet (takt join-command --windows prints how)", true
	}
	vmOnly := j.WindowsDeclared()
	for _, m := range machines {
		if m.HasFeature("windows-vm") || (!vmOnly && NativeWindows(m) && m.Link) {
			return "", false // the usual reasons say why it waits for them
		}
	}
	if !slices.ContainsFunc(machines, model.Machine.WindowsVMsOn) {
		if vmOnly && slices.ContainsFunc(machines, func(m model.Machine) bool { return NativeWindows(m) && m.Link }) {
			return WindowsVMsOff + "; " + WindowsVMsOnlyNote, true
		}
		return WindowsVMsOff, true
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
	return "needs windows: no machine runs Windows VMs (a Linux machine with KVM does once libvirt is installed)", true
}

// NativeWindows says whether m is a Windows machine that joined the fleet
// itself (not a Windows job's own VM): it runs Windows jobs natively.
func NativeWindows(m model.Machine) bool {
	return m.OS == "windows" && m.EphemeralJob == ""
}

// InWindowsVM says whether j runs in a fresh Windows VM on m: a Windows
// job on a KVM host, rather than natively on a Windows machine.
func InWindowsVM(m model.Machine, j model.Job) bool {
	return IsWindowsVMJob(j) && !NativeWindows(m)
}

// nativeWindowsRefusal is why a Windows machine can't take j, or "". It
// runs Windows jobs only (a job without --feature windows expects a Unix
// shell and tools), and checks them out with Git for Windows.
func nativeWindowsRefusal(m model.Machine, j model.Job) string {
	if !NativeWindows(m) || j.Here {
		return ""
	}
	if !IsWindowsVMJob(j) {
		return "a Windows machine; it runs Windows jobs (--feature windows) only"
	}
	if !m.HasFeature("git") {
		return "needs Git for Windows to check jobs out (see the note on " + m.Name + ")"
	}
	return ""
}
