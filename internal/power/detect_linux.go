package power

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// Detect reports whether this Linux machine can sleep and be woken. A
// virtual machine can't be woken by a magic packet: it says so, with no
// fixes for a network card or a sleep permission it doesn't need.
func Detect() *Info {
	info := &Info{}
	if virt := Virtual(); virt != "" {
		info.Virtual = virt
		info.Reason = CloudVMReason
		return info
	}
	ifname := defaultRouteIface()
	if ifname == "" {
		info.Reason = "no default route"
		info.Fix = "connect it to the LAN"
	} else {
		info.Iface = ifname
		if iface, err := net.InterfaceByName(ifname); err == nil {
			info.MAC = iface.HardwareAddr.String()
			info.Broadcast = broadcastOf(iface)
		}
		detectLinuxWake(info, ifname)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "busctl", "call", "org.freedesktop.login1", "/org/freedesktop/login1",
		"org.freedesktop.login1.Manager", "CanSuspend").Output()
	if err == nil && LogindCanSuspend(string(out)) == "yes" {
		info.CanSuspend = true
	} else if _, system := paths.SystemInstall(); system {
		// Setup writes the rule, and repair puts it back.
		info.SuspendFix = "sudo takt system repair"
	} else {
		info.SuspendFix = PolkitSuspendRule(os.Getenv("USER"))
	}
	return info
}

func detectLinuxWake(info *Info, ifname string) {
	if _, err := os.Stat(filepath.Join("/sys/class/net", ifname, "wireless")); err == nil {
		info.Reason = ifname + " is Wi-Fi, and waking over Wi-Fi rarely works"
		if len(WiredInterfaces()) == 0 {
			info.Unfixable = NoWiredEthernet
		} else {
			info.Fix = "connect it with an Ethernet cable"
		}
		return
	}
	sys, system := paths.SystemInstall()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	magic, known := false, false
	_, lookErr := exec.LookPath("ethtool")
	haveEthtool := lookErr == nil
	if out, err := exec.CommandContext(ctx, "ethtool", ifname).Output(); err == nil {
		if can, said := EthtoolSupportsMagic(string(out)); said && !can {
			// No setting turns it on: nothing to offer but another card.
			info.Reason = ifname + "'s network card can't wake the machine (it supports no Wake-on-LAN)"
			info.Unfixable = CardCantWake
			return
		}
		magic, known = EthtoolMagic(string(out))
	}
	conn := ""
	if out, err := exec.CommandContext(ctx, "nmcli", "-t", "-f", "NAME,DEVICE", "connection", "show", "--active").Output(); err == nil {
		conn = NMConnection(string(out), ifname)
	}
	// Without root ethtool may not read it: the whole-machine install's
	// last setup or repair, as root, recorded what it found.
	rec, haveRec := Setup{}, false
	if system {
		rec, haveRec = ReadSetup(sys.State)
		haveRec = haveRec && rec.Iface == ifname
	}
	if !known && haveRec && rec.Failed == "" {
		magic, known = rec.Magic, true
	}
	if !known && conn != "" {
		if out, err := exec.CommandContext(ctx, "nmcli", "-g", "802-3-ethernet.wake-on-lan", "connection", "show", conn).Output(); err == nil {
			magic = NMMagic(string(out))
		}
	}
	wakeupPath := filepath.Join("/sys/class/net", ifname, "device/power/wakeup")
	wakeup, _ := os.ReadFile(wakeupPath)
	deviceWakes := strings.TrimSpace(string(wakeup)) == "enabled"

	var reasons, fixes []string
	switch {
	case magic:
	case system && haveRec && rec.Failed != "":
		// Setup tried, as root, and the card refused: its firmware's.
		reasons = append(reasons, "Wake-on-LAN is off on "+ifname+", and setup couldn't turn it on ("+rec.Failed+")")
		fixes = append(fixes, "turn on Wake-on-LAN in its firmware (BIOS or UEFI) settings, then run: sudo takt system repair")
	case system:
		reasons = append(reasons, "Wake-on-LAN is off on "+ifname)
		fixes = append(fixes, "sudo takt system repair")
	default:
		reasons = append(reasons, "Wake-on-LAN is off on "+ifname)
		// Modified, never brought up again: that drops the connection.
		if conn != "" {
			fixes = append(fixes, fmt.Sprintf("sudo nmcli connection modify %q 802-3-ethernet.wake-on-lan magic", conn))
		}
		if !haveEthtool {
			fixes = append(fixes, "install ethtool ("+EthtoolInstall+")")
		}
		fixes = append(fixes, fmt.Sprintf("sudo ethtool -s %s wol g", ifname))
	}
	switch {
	case deviceWakes:
	case system:
		// Setup enables it, and repair at every start of the worker.
		reasons = append(reasons, ifname+"'s device may not wake the machine")
		if len(fixes) == 0 {
			fixes = append(fixes, "sudo takt system repair")
		}
	default:
		reasons = append(reasons, ifname+"'s device may not wake the machine")
		fixes = append(fixes, fmt.Sprintf(`sudo tee /etc/udev/rules.d/81-takt-wake.rules >/dev/null <<'EOF'
ACTION=="add", SUBSYSTEM=="net", KERNEL=="%s", ATTR{device/power/wakeup}="enabled"
EOF
echo enabled | sudo tee %s`, ifname, wakeupPath))
	}
	if len(reasons) == 0 {
		info.Wakeable = info.MAC != ""
		if !info.Wakeable {
			info.Reason, info.Fix = ifname+" has no hardware address", "use a wired Ethernet interface"
		}
		return
	}
	info.Reason = strings.Join(reasons, "; ")
	info.Fix = strings.Join(fixes, "\n")
}

func defaultRouteIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 2 && fields[1] == "00000000" && fields[0] != "lo" {
			return fields[0]
		}
	}
	return ""
}

// Virtual names the hypervisor when this machine is a virtual machine
// (systemd-detect-virt --vm: kvm, vmware, microsoft, xen...), else "".
// Without systemd-detect-virt, the CPU's hypervisor flag says it.
func Virtual() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemd-detect-virt", "--vm").Output()
	if v := strings.TrimSpace(string(out)); err == nil && v != "" && v != "none" {
		return v
	}
	if _, err := exec.LookPath("systemd-detect-virt"); err == nil {
		return "" // it answered none
	}
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil && CPUInfoHypervisor(string(data)) {
		return "vm"
	}
	return ""
}
