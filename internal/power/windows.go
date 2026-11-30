package power

import "strings"

// WindowsAdapter is the network adapter a Windows machine reaches the LAN
// through, as detect_windows.go finds it.
type WindowsAdapter struct {
	Name        string // its friendly name: "Wi-Fi", "Ethernet 2"
	Description string // the device: "Realtek USB GbE Family Controller"
	Wireless    bool
}

// windowsSuspendFix says why Takt doesn't put a Windows machine to sleep.
const windowsSuspendFix = "none yet: Takt doesn't put Windows machines to sleep"

// WindowsWake fills in whether a magic packet wakes the machine through
// a: never over Wi-Fi, and over Ethernet only when Windows lets that
// adapter wake the computer (armed is `powercfg /devicequery wake_armed`,
// read is false when it couldn't be read). It reads settings only.
func WindowsWake(info *Info, a WindowsAdapter, armed string, read bool) {
	info.CanSuspend, info.SuspendFix = false, windowsSuspendFix
	switch {
	case a.Name == "":
		info.Reason = "it isn't connected to a network Takt can see"
		info.Fix = "connect it by Ethernet"
	case a.Wireless:
		info.Reason = "it reaches the network over Wi-Fi (" + a.Name + "), and a magic packet can't wake it there"
		info.Fix = "connect it by Ethernet, and let that adapter wake the computer (Device Manager, the adapter's Power Management)"
	case !read:
		info.Reason = "Windows didn't say which devices may wake it (powercfg /devicequery wake_armed)"
		info.Fix = "none known"
	case !armedFor(armed, a.Description):
		info.Reason = "its network adapter (" + a.Description + ") isn't allowed to wake the computer"
		info.Fix = "in Device Manager, open " + a.Description + ", and on Power Management tick \"Allow this device to wake the computer\" and \"Only allow a magic packet to wake the computer\""
	default:
		info.Wakeable = true
	}
}

// armedFor says whether powercfg's list of devices that may wake the
// computer names the adapter.
func armedFor(armed, desc string) bool {
	if desc == "" {
		return false
	}
	for _, line := range strings.Split(armed, "\n") {
		if strings.EqualFold(strings.TrimSpace(line), desc) {
			return true
		}
	}
	return false
}
