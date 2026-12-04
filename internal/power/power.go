// Package power tells whether a machine can be put to sleep and woken over
// the network, and sends the packet that wakes it. A whole-machine install
// turns these settings on where it can (sysinstall's power setup); the
// worker only reads them, and when something is still off says what's off
// and what turns it on.
package power

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
)

// Info is what a worker reports about sleeping and waking.
type Info struct {
	Wakeable   bool   `json:"wakeable"`              // a magic packet to MAC wakes it from sleep
	Iface      string `json:"iface,omitempty"`       // the interface it reaches the LAN on
	MAC        string `json:"mac,omitempty"`         // that interface's hardware address
	Broadcast  string `json:"broadcast,omitempty"`   // its subnet's broadcast address
	Reason     string `json:"reason,omitempty"`      // why it isn't wakeable
	Fix        string `json:"fix,omitempty"`         // the command(s) that make it wakeable
	CanSuspend bool   `json:"can_suspend"`           // the worker may put it to sleep without a password
	SuspendFix string `json:"suspend_fix,omitempty"` // what lets it

	// SuspendReason is why the worker can't put it to sleep, where that
	// isn't a missing permission (a Windows machine with no sleep state).
	SuspendReason string `json:"suspend_reason,omitempty"`

	// SleepsItself says the OS, not Takt, puts it to sleep: its own idle
	// timer, after IdleSleepMin minutes (a Windows machine whose only sleep
	// is Modern Standby, which no program can start). Takt keeps it awake
	// while it works, and wakes it with a magic packet as any other.
	SleepsItself bool `json:"sleeps_itself,omitempty"`
	IdleSleepMin int  `json:"idle_sleep_min,omitempty"`

	// Virtual names the hypervisor of a virtual machine (kvm, vmware): a
	// cloud VM that no magic packet wakes, so Takt neither sleeps it nor
	// offers Wake-on-LAN fixes for it.
	Virtual string `json:"virtual,omitempty"`

	// Unfixable is why no setting can make it sleep and wake, in a few
	// words ("no built-in Ethernet"): the dashboard then shows no Auto-sleep
	// at all, only this.
	Unfixable string `json:"unfixable,omitempty"`
}

// The short reasons nothing can make a machine sleep and wake.
const (
	NoBuiltInEthernet = "no built-in Ethernet"
	NoWiredEthernet   = "no wired Ethernet"
	CardCantWake      = "its Ethernet card can't wake it"
)

// CloudVMReason is why Takt won't sleep a virtual machine.
const CloudVMReason = "a cloud VM can't be woken by Wake-on-LAN"

// Ready says whether Takt may put the machine to sleep: it can suspend it,
// and can wake it again.
func (i *Info) Ready() bool { return i != nil && i.Wakeable && i.CanSuspend }

// WhyNot says what stops Takt from putting the machine to sleep, with the fix.
func (i *Info) WhyNot() string {
	switch {
	case i == nil:
		return "its worker doesn't report whether it can sleep (update it)"
	case i.Virtual != "":
		return CloudVMReason
	}
	var why []string
	if !i.Wakeable {
		if i.Fix == "" {
			why = append(why, "it can't be woken over the network: "+i.Reason)
		} else {
			why = append(why, fmt.Sprintf("it can't be woken over the network: %s. Fix: %s", i.Reason, i.Fix))
		}
	}
	if !i.CanSuspend {
		if i.SuspendReason != "" {
			why = append(why, fmt.Sprintf("its worker can't put it to sleep: %s. Fix: %s", i.SuspendReason, i.SuspendFix))
		} else {
			why = append(why, "its worker can't put it to sleep without a password. Fix: "+i.SuspendFix)
		}
	}
	return strings.Join(why, "; and ")
}

// MagicPacket is the Wake-on-LAN packet for mac: six 0xff bytes, then the
// address sixteen times.
func MagicPacket(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return nil, err
	}
	if len(hw) != 6 {
		return nil, fmt.Errorf("%s isn't an Ethernet address", mac)
	}
	pkt := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		pkt = append(pkt, 0xff)
	}
	for i := 0; i < 16; i++ {
		pkt = append(pkt, hw...)
	}
	return pkt, nil
}

// Wake sends the magic packet for mac to UDP port 9 on each address given
// (a subnet broadcast, 255.255.255.255), and returns the first error if every
// send failed.
func Wake(mac string, addrs ...string) error {
	pkt, err := MagicPacket(mac)
	if err != nil {
		return err
	}
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return err
	}
	defer conn.Close()
	var firstErr error
	sent := 0
	for _, a := range addrs {
		if a == "" {
			continue
		}
		dst, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(a, "9"))
		if err == nil {
			_, err = conn.WriteTo(pkt, dst)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sent++
	}
	if sent == 0 && firstErr != nil {
		return firstErr
	}
	return nil
}

// EthtoolInstall installs ethtool on each distribution family.
const EthtoolInstall = "Arch: sudo pacman -Syu --needed ethtool; Fedora: sudo dnf install ethtool; Debian/Ubuntu: sudo apt install ethtool"

var (
	ethtoolWakeOn    = regexp.MustCompile(`(?m)^\s*Wake-on:\s*(\S+)`)
	ethtoolSupported = regexp.MustCompile(`(?m)^\s*Supports Wake-on:\s*(\S+)`)
)

// EthtoolSupportsMagic reads `ethtool <iface>`: whether the card can wake
// the machine on a magic packet at all (Supports Wake-on lists g), and
// whether the output said. A card that can't has no setting to turn on.
func EthtoolSupportsMagic(out string) (can, known bool) {
	m := ethtoolSupported.FindStringSubmatch(out)
	if m == nil {
		return false, false
	}
	return strings.Contains(m[1], "g"), true
}

// EthtoolMagic reads `ethtool <iface>`: whether Wake-on includes magic packets
// (g), and whether the output said anything at all.
func EthtoolMagic(out string) (on, known bool) {
	m := ethtoolWakeOn.FindStringSubmatch(out)
	if m == nil {
		return false, false
	}
	return strings.Contains(m[1], "g"), true
}

// NMMagic reads `nmcli -g 802-3-ethernet.wake-on-lan connection show <c>`.
// "default" leaves it to NetworkManager's global default, which is off.
func NMMagic(out string) bool {
	for _, f := range strings.FieldsFunc(strings.TrimSpace(out), func(r rune) bool { return r == ',' || r == ' ' || r == '|' }) {
		if f == "magic" {
			return true
		}
	}
	return false
}

// NMConnection finds the active connection on iface in
// `nmcli -t -f NAME,DEVICE connection show --active`.
func NMConnection(out, iface string) string {
	for _, line := range strings.Split(out, "\n") {
		if i := strings.LastIndex(line, ":"); i > 0 && line[i+1:] == iface {
			return strings.ReplaceAll(line[:i], `\:`, ":")
		}
	}
	return ""
}

// LogindCanSuspend reads `busctl call … CanSuspend`, e.g. `s "yes"`.
func LogindCanSuspend(out string) string {
	out = strings.TrimSpace(out)
	out = strings.TrimPrefix(out, "s ")
	return strings.Trim(out, `"`)
}

var pmsetWomp = regexp.MustCompile(`(?m)^\s*womp\s+(\d)`)

// PmsetWomp reads `pmset -g`: whether "Wake for network access" is on.
func PmsetWomp(out string) bool {
	m := pmsetWomp.FindStringSubmatch(out)
	return m != nil && m[1] == "1"
}

// MacPortName finds the hardware port of device in
// `networksetup -listallhardwareports`, e.g. "Ethernet" or "USB 10/100/1G/2.5G LAN".
func MacPortName(out, device string) string {
	port := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Hardware Port: "); ok {
			port = v
		} else if v, ok := strings.CutPrefix(line, "Device: "); ok && v == device {
			return port
		}
	}
	return ""
}

// MacWakeProblems says what keeps a Mac from waking over the network, and
// how to fix each, from `networksetup -listallhardwareports` (ports), `pmset
// -g` (pm) and the default route's interface. A Mac wakes only through its
// built-in Ethernet; one that has none (most laptops) can't be woken at all,
// so it gets the reason and no fix: no model list needed, the Mac lists its
// own ports. A laptop listens on the charger only (pmset -c), so it doesn't
// drain its battery.
func MacWakeProblems(ports, pm, iface string, laptop bool) (reasons, fixes []string) {
	builtIn := MacBuiltInEthernet(ports)
	if builtIn == "" {
		return []string{"this Mac has no built-in Ethernet port, and a Mac wakes over the network only through one, never over Wi-Fi or a USB adapter"}, nil
	}
	if port := MacPortName(ports, iface); !isBuiltInEthernet(port) {
		if port == "" {
			port = iface
		}
		reasons = append(reasons, "it reaches the LAN through "+port+", and a Mac wakes only through its built-in Ethernet")
		fixes = append(fixes, "plug the network cable into the Mac's built-in Ethernet port ("+builtIn+")")
	}
	if !PmsetWomp(pm) {
		reasons = append(reasons, `"Wake for network access" is off`)
		fixes = append(fixes, "sudo pmset "+PmsetWompScope(laptop)+" womp 1")
	}
	return reasons, fixes
}

// PmsetWompScope is the pmset flag "Wake for network access" is set with:
// the charger only on a laptop (-c), so it doesn't drain the battery
// listening, every power source on a desktop (-a).
func PmsetWompScope(laptop bool) string {
	if laptop {
		return "-c"
	}
	return "-a"
}

// MacHasBattery reads `pmset -g batt`: whether this Mac has a battery, a
// laptop.
func MacHasBattery(batt string) bool { return strings.Contains(batt, "InternalBattery") }

// PmsetCustomWomp reads `pmset -g custom`: womp under each power source
// ("AC Power", "Battery Power"), "0" or "1".
func PmsetCustomWomp(out string) map[string]string {
	got := map[string]string{}
	source := ""
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasSuffix(t, ":") && !strings.HasPrefix(line, " ") {
			source = strings.TrimSuffix(t, ":")
			continue
		}
		if f := strings.Fields(t); len(f) == 2 && f[0] == "womp" && source != "" {
			got[source] = f[1]
		}
	}
	return got
}

// MacBuiltInEthernet finds the built-in Ethernet port's device, if any.
// MacHardwareAddress is the permanent "Ethernet Address" networksetup lists
// for a device: what a magic packet must carry, whatever the interface
// reports while the Mac is going to sleep.
func MacHardwareAddress(out, device string) string {
	dev := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Device: "); ok {
			dev = v
		} else if v, ok := strings.CutPrefix(line, "Ethernet Address: "); ok && dev == device {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return ""
}

// PlausibleMAC rejects addresses no magic packet can wake: empty, all zeros,
// or a placeholder like 02:00:00:00:00:00 an interface reports while it goes
// down.
func PlausibleMAC(mac string) bool {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return false
	}
	nonzero := 0
	for _, b := range hw[1:] {
		if b != 0 {
			nonzero++
		}
	}
	return nonzero > 0
}

func MacBuiltInEthernet(out string) string {
	port := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Hardware Port: "); ok {
			port = v
		} else if v, ok := strings.CutPrefix(line, "Device: "); ok && isBuiltInEthernet(port) {
			return v
		}
	}
	return ""
}

// isBuiltInEthernet says whether a macOS hardware port is the built-in
// Ethernet: only that one wakes a Mac, never a USB or Thunderbolt adapter.
func isBuiltInEthernet(port string) bool {
	p := strings.ToLower(port)
	return strings.HasPrefix(p, "ethernet") && !strings.Contains(p, "usb") && !strings.Contains(p, "thunderbolt") && !strings.Contains(p, "adapter")
}

// SuspendRulePath is where the polkit rule that lets Takt's worker suspend
// the machine lives.
const SuspendRulePath = "/etc/polkit-1/rules.d/50-takt-suspend.rules"

// SuspendRule is that rule's body: user may suspend the machine without a
// password, as a background service must.
func SuspendRule(user string) string {
	return fmt.Sprintf(`polkit.addRule(function(action, subject) {
  if ((action.id == "org.freedesktop.login1.suspend" ||
       action.id == "org.freedesktop.login1.suspend-multiple-sessions") &&
      subject.user == %q) {
    return polkit.Result.YES;
  }
});
`, user)
}

// PolkitSuspendRule is the command that writes SuspendRule for user.
func PolkitSuspendRule(user string) string {
	return "sudo tee " + SuspendRulePath + " >/dev/null <<'EOF'\n" + SuspendRule(user) + "EOF"
}

// broadcastOf returns the IPv4 broadcast address of iface's LAN.
func broadcastOf(iface *net.Interface) string {
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	nets := make([]*net.IPNet, 0, len(addrs))
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			nets = append(nets, ipn)
		}
	}
	return BroadcastOf(nets)
}

// BroadcastOf is the broadcast address of the first private IPv4 subnet
// among addrs, or "": a magic packet is a LAN broadcast, so a public
// address (a cloud VM's, often a /32 whose "broadcast" is the address
// itself) or a point-to-point link is never one.
func BroadcastOf(addrs []*net.IPNet) string {
	for _, ipn := range addrs {
		ip4 := ipn.IP.To4()
		if ip4 == nil || len(ipn.Mask) != 4 || !ip4.IsPrivate() {
			continue
		}
		if ones, _ := ipn.Mask.Size(); ones > 30 {
			continue
		}
		b := make(net.IP, 4)
		for i := range b {
			b[i] = ip4[i] | ^ipn.Mask[i]
		}
		return b.String()
	}
	return ""
}

// CPUInfoHypervisor reads /proc/cpuinfo: whether the CPU flags include
// hypervisor, which x86 CPUs show inside a virtual machine.
func CPUInfoHypervisor(cpuinfo string) bool {
	for _, line := range strings.Split(cpuinfo, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(k) == "flags" {
			return slices.Contains(strings.Fields(v), "hypervisor")
		}
	}
	return false
}
