package sched

import (
	"slices"
	"strconv"
	"strings"

	"takt.now/takt/internal/model"
)

// WindowsVMsOff is why a Windows job waits when no machine has Windows VMs on.
const WindowsVMsOff = "needs windows: no machine has Windows VMs on (turn them on in a machine's ⋯ menu on the dashboard, or with takt machine set <machine> --windows on)"

// WindowsVMWait words why a Windows job waits when no machine runs Windows
// VMs yet: what each KVM host is doing about it ("needs windows: workstation is
// building its Windows image (34%)"), from the notes its worker reports.
// ok is false when the job doesn't ask for Windows or a machine runs
// Windows VMs or a Windows machine joined, so the reason lies elsewhere.
//
// Windows VMs are a setting of each machine, off unless someone turns them
// on, so a job that asks for Windows when no machine has them on says how.
func WindowsVMWait(machines []model.Machine, features []string) (string, bool) {
	asks := false
	for _, f := range features {
		asks = asks || f == "windows" || f == "windows-vm"
	}
	if !asks {
		return "", false
	}
	for _, m := range machines {
		if m.HasFeature("windows-vm") || (NativeWindows(m) && m.Link) {
			return "", false // the usual reasons say why it waits for them
		}
	}
	if !slices.ContainsFunc(machines, model.Machine.WindowsVMsOn) {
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
