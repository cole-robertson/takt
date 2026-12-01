package sched

import (
	"slices"
	"time"

	"takt.now/takt/internal/model"
)

// The VM kinds a job runs in on the physical machine that runs it. A VM job
// is always recorded and shown under that machine with its kind as a tag;
// the VM itself (and a Windows job's own worker in it) is never a machine
// of its own to anyone using Takt.
const (
	VMMacOS   = "macOS VM"
	VMLinux   = "Linux VM"
	VMWindows = "Windows VM"
)

// VMKind names the VM j runs in on m, the physical machine it was placed
// on, or "" when it runs on m itself (a container on a Linux machine, a
// --here job, a job a Windows machine runs natively).
func VMKind(m model.Machine, j model.Job) string {
	switch {
	case j.Here:
		return "" // in the live checkout on the machine itself
	case InWindowsVM(m, j):
		return VMWindows
	case InDockerVM(m, j):
		return VMLinux
	case m.OS == "darwin" && j.Container == nil && j.SnapshotRef != "":
		return VMMacOS // a shipped job on a Mac runs in a fresh macOS VM
	}
	return ""
}

// inAvoidableVM says whether j would run in a VM on m that a machine of
// another kind runs it without: a container job in a Mac's Linux VM or a
// Windows machine's WSL 2 distro (a Linux machine runs it on its own
// Docker), a Windows job in a Windows VM (a Windows machine runs it
// itself). A VM costs boot time and a share of its host, so placement
// prefers the machine that needs none. A job that must run in a VM (its
// project declares its Windows setup, it asks for windows-vm, a macOS job)
// has nothing to prefer.
func inAvoidableVM(m model.Machine, j model.Job) bool {
	switch VMKind(m, j) {
	case VMLinux:
		return true
	case VMWindows:
		return !wantsWindowsVM(j)
	}
	return false
}

// vmPlacementNote says why j runs in a VM on m while the fleet has a
// machine that could run it without one, or "" when it doesn't run in
// such a VM or no such machine could ever take it. nativeOvercommits says
// one had room, but only by overcommitting its cores.
func vmPlacementNote(machines []model.Machine, m model.Machine, j model.Job, n model.Needs, nativeOvercommits bool, now time.Time) string {
	if !inAvoidableVM(m, j) {
		return ""
	}
	if !slices.ContainsFunc(machines, func(o model.Machine) bool {
		return o.Name != m.Name && !inAvoidableVM(o, j) && MachineFitsStatic(o, j, n, now)
	}) {
		return ""
	}
	where, kind := "a Windows VM on "+m.Name, "Windows"
	if VMKind(m, j) == VMLinux {
		kind, where = "Linux", "the Linux VM on "+m.Name
		if NativeWindows(m) {
			where = "WSL2 on " + m.Name
		}
	}
	why := "no " + kind + " machine has room"
	if nativeOvercommits {
		why = "every " + kind + " machine with room would have to overcommit its cores"
	}
	return "running in " + where + ": " + why
}
