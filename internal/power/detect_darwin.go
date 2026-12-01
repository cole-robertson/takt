package power

import (
	"context"
	"net"
	"os/exec"
	"strings"
	"time"
)

// Detect reports whether this Mac can sleep and be woken: "Wake for network
// access" is on and the Mac is on its built-in Ethernet, the only interface
// a magic packet wakes it through.
func Detect() *Info {
	info := &Info{CanSuspend: true} // pmset sleepnow needs no password
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "route", "-n", "get", "default").Output()
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "interface: "); ok {
			info.Iface = v
		}
	}
	if info.Iface != "" {
		if iface, err := net.InterfaceByName(info.Iface); err == nil {
			info.MAC = iface.HardwareAddr.String()
			info.Broadcast = broadcastOf(iface)
		}
	}
	ports, _ := exec.CommandContext(ctx, "networksetup", "-listallhardwareports").Output()
	pm, _ := exec.CommandContext(ctx, "pmset", "-g").Output()
	port := MacPortName(string(ports), info.Iface)
	if hw := MacHardwareAddress(string(ports), info.Iface); PlausibleMAC(hw) {
		info.MAC = hw
	}
	var reasons, fixes []string
	if !isBuiltInEthernet(port) {
		if port == "" {
			port = info.Iface
		}
		reasons = append(reasons, "it reaches the LAN through "+port+", and a Mac wakes only through its built-in Ethernet")
		if dev := MacBuiltInEthernet(string(ports)); dev != "" {
			fixes = append(fixes, "plug the network cable into the Mac's built-in Ethernet port ("+dev+")")
		} else {
			fixes = append(fixes, "connect the Mac with its built-in Ethernet port")
		}
	}
	if !PmsetWomp(string(pm)) {
		reasons = append(reasons, `"Wake for network access" is off`)
		fixes = append(fixes, "sudo pmset -a womp 1")
	}
	if len(reasons) == 0 && info.MAC != "" {
		info.Wakeable = true
		return info
	}
	info.Reason = strings.Join(reasons, "; ")
	info.Fix = strings.Join(fixes, ", and ")
	return info
}

// Virtual says "vm" when this Mac is a virtual machine, else "".
func Virtual() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "sysctl", "-n", "kern.hv_vmm_present").Output()
	if strings.TrimSpace(string(out)) == "1" {
		return "vm"
	}
	return ""
}
