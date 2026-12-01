package sched

import "takt.now/takt/internal/model"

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
