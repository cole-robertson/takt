// Package power tells whether a machine can be put to sleep and woken over
// the network, and sends the packet that wakes it. Takt only reads these
// settings, never changes them: when something is off, it says what's off and
// the exact command that turns it on.
package power

import (
	"fmt"
	"net"
	"regexp"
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
}

// Ready says whether Takt may put the machine to sleep: it can suspend it,
// and can wake it again.
func (i *Info) Ready() bool { return i != nil && i.Wakeable && i.CanSuspend }

// WhyNot says what stops Takt from putting the machine to sleep, with the fix.
func (i *Info) WhyNot() string {
	switch {
	case i == nil:
		return "its worker doesn't report whether it can sleep (update it)"
	}
	var why []string
	if !i.Wakeable {
		why = append(why, fmt.Sprintf("it can't be woken over the network: %s. Fix: %s", i.Reason, i.Fix))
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
const EthtoolInstall = "Arch: sudo pacman -S --needed ethtool; Fedora: sudo dnf install ethtool; Debian/Ubuntu: sudo apt install ethtool"

var ethtoolWakeOn = regexp.MustCompile(`(?m)^\s*Wake-on:\s*(\S+)`)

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

// PolkitSuspendRule lets user suspend the machine without a password, as a
// background service must.
func PolkitSuspendRule(user string) string {
	return fmt.Sprintf(`sudo tee /etc/polkit-1/rules.d/50-takt-suspend.rules >/dev/null <<'EOF'
polkit.addRule(function(action, subject) {
  if ((action.id == "org.freedesktop.login1.suspend" ||
       action.id == "org.freedesktop.login1.suspend-multiple-sessions") &&
      subject.user == %q) {
    return polkit.Result.YES;
  }
});
EOF`, user)
}

// broadcastOf returns the IPv4 broadcast address of iface.
func broadcastOf(iface *net.Interface) string {
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipn.IP.To4()
		if ip4 == nil || len(ipn.Mask) != 4 {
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
