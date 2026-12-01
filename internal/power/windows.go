package power

import (
	"fmt"
	"strings"
)

// WindowsAdapter is the network adapter a Windows machine reaches the LAN
// through, as detect_windows.go finds it.
type WindowsAdapter struct {
	Name        string // its friendly name: "Wi-Fi", "Ethernet 2"
	Description string // the device: "Realtek USB GbE Family Controller"
	Wireless    bool
}

// WindowsPower is what Windows says about sleeping and waking, read
// without administrator rights.
type WindowsPower struct {
	// Armed is `powercfg /devicequery wake_armed`, the devices allowed to
	// wake the computer; ArmedRead is false when it couldn't be read.
	Armed     string
	ArmedRead bool
	// MagicPacket is whether the adapter wakes on a magic packet (its
	// *WakeOnMagicPacket driver setting): Enabled or Disabled, "" when its
	// driver doesn't say.
	MagicPacket string
	// CapsRead says the sleep states below were read (GetPwrCapabilities).
	CapsRead bool
	S3       bool // classic sleep (S3): the network card stays powered to wake it
	// ModernStandby is S0 low power idle, the only sleep many laptops have.
	ModernStandby bool
	// StandbyNetwork is "Networking connectivity in Standby" in the active
	// power plan on AC power: 0 off, 1 on, 2 managed by Windows, -1 unknown.
	StandbyNetwork int
	// IdleSleepSec is "Sleep after" in the active power plan on AC power,
	// in seconds: 0 never, -1 unknown.
	IdleSleepSec int
}

// WindowsWake fills in whether a magic packet wakes the machine through a,
// and whether the worker may put it to sleep. A magic packet never wakes
// it over Wi-Fi; over Ethernet only when Windows lets that adapter wake the
// computer and the adapter listens for magic packets, and, on a machine
// whose only sleep is Modern Standby, only when the network stays on in
// standby. Every fix needs an administrator, which Takt never is: it reads
// these settings and says what to change.
func WindowsWake(info *Info, a WindowsAdapter, p WindowsPower) {
	windowsSuspend(info, p)
	switch {
	case a.Name == "":
		info.Reason = "it isn't connected to a network Takt can see"
		info.Fix = "connect it by Ethernet"
		return
	case a.Wireless:
		info.Reason = "it reaches the network over Wi-Fi (" + a.Name + "), and a magic packet can't wake it there"
		info.Fix = "connect it by Ethernet, then check again"
		return
	}
	var reasons, fixes []string
	switch {
	case !p.ArmedRead:
		reasons = append(reasons, "Windows didn't say which devices may wake it (powercfg /devicequery wake_armed)")
	case !armedFor(p.Armed, a.Description):
		reasons = append(reasons, "its network adapter ("+a.Description+") isn't allowed to wake the computer")
		fixes = append(fixes, fmt.Sprintf(`powercfg /deviceenablewake "%s"`, a.Description))
	}
	switch p.MagicPacket {
	case "Disabled":
		reasons = append(reasons, "Wake on Magic Packet is off on "+a.Name)
		fixes = append(fixes, fmt.Sprintf("Enable-NetAdapterPowerManagement -Name '%s' -WakeOnMagicPacket", psQuote(a.Name)))
	case "Unsupported":
		reasons = append(reasons, a.Name+" ("+a.Description+") can't wake on a magic packet")
		fixes = append(fixes, "connect it with an Ethernet adapter that supports Wake-on-LAN")
	}
	if p.CapsRead && p.ModernStandby && !p.S3 && p.StandbyNetwork == 0 {
		reasons = append(reasons, "it sleeps in Modern Standby with the network off (Networking connectivity in Standby is disabled), so no packet reaches it")
		fixes = append(fixes, "powercfg /setacvalueindex SCHEME_CURRENT SUB_NONE CONNECTIVITYINSTANDBY 1\npowercfg /setactive SCHEME_CURRENT")
	}
	if len(reasons) == 0 {
		info.Wakeable = true
		return
	}
	info.Reason = strings.Join(reasons, "; ")
	if len(fixes) > 0 {
		info.Reason += " (changing that needs an administrator: run the fix in PowerShell as administrator)"
		info.Fix = strings.Join(fixes, "\n")
	} else {
		info.Fix = "none known"
	}
}

// windowsSuspend says whether the worker may put the machine to sleep:
// SetSuspendState needs only the shutdown privilege every local user has,
// and a sleep state to enter.
func windowsSuspend(info *Info, p WindowsPower) {
	switch {
	case !p.CapsRead:
		info.SuspendReason = "Windows didn't say which sleep states it has (GetPwrCapabilities)"
		info.SuspendFix = "none known"
	case !p.S3 && !p.ModernStandby:
		info.SuspendReason = "Windows offers no sleep state on it (powercfg /a lists why)"
		info.SuspendFix = "turn sleep on in the firmware settings, if it has it"
	case !p.S3:
		// Modern Standby is entered only by the power button, the lid, the
		// Start menu or Windows' own sleep timer; SetSuspendState fails with
		// ERROR_NOT_SUPPORTED, and Microsoft documents no other call. So
		// Windows' timer sleeps it: the worker holds it awake only while it
		// runs a job, and Takt wakes it for work.
		const why = "its only sleep is Modern Standby, which no program can start (SetSuspendState fails with ERROR_NOT_SUPPORTED), so only Windows' own sleep timer can sleep it when idle"
		switch {
		case p.IdleSleepSec > 0:
			info.CanSuspend, info.SleepsItself = true, true
			info.IdleSleepMin = (p.IdleSleepSec + 59) / 60
		case p.IdleSleepSec == 0:
			info.SuspendReason = why + ", and that timer is set to never when plugged in"
			info.SuspendFix = "in Settings > System > Power & battery > Screen, sleep & hibernate timeouts, set \"Make my device sleep after\" when plugged in (30 minutes, say)"
		default:
			info.SuspendReason = why + ", and Takt couldn't read that timer"
			info.SuspendFix = "none known"
		}
	default:
		info.CanSuspend = true
	}
}

// psQuote doubles the single quotes in s for a single-quoted PowerShell string.
func psQuote(s string) string { return strings.ReplaceAll(s, "'", "''") }

// RegistryMagicPacket reads an adapter's *WakeOnMagicPacket driver
// setting: "1" on, "0" off.
func RegistryMagicPacket(v string, ok bool) string {
	switch strings.TrimSpace(v) {
	case "1":
		return "Enabled"
	case "0":
		if ok {
			return "Disabled"
		}
	}
	return ""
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
