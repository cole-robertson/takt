package power

import (
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// WakeMagic is ethtool's Wake-on-LAN option for magic packets (g).
const WakeMagic uint32 = 1 << 5

// ethtool's ioctl commands (linux/ethtool.h).
const (
	ethtoolGWOL = 0x5
	ethtoolSWOL = 0x6
)

type ethtoolWolinfo struct {
	cmd       uint32
	supported uint32
	wolopts   uint32
	sopass    [6]byte
}

// ifreq with ifr_data: the name, then a union this pointer starts.
type ifreqData struct {
	name [unix.IFNAMSIZ]byte
	data unsafe.Pointer
	_    [24]byte
}

func ethtoolWol(iface string, w *ethtoolWolinfo) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var ifr ifreqData
	copy(ifr.name[:unix.IFNAMSIZ-1], iface)
	ifr.data = unsafe.Pointer(w)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCETHTOOL, uintptr(unsafe.Pointer(&ifr))); errno != 0 {
		return errno
	}
	return nil
}

// GetWoL reads iface's Wake-on-LAN: the options its card supports and the
// ones on (ethtool's bits; WakeMagic is g). It needs root.
func GetWoL(iface string) (supported, on uint32, err error) {
	w := ethtoolWolinfo{cmd: ethtoolGWOL}
	if err := ethtoolWol(iface, &w); err != nil {
		return 0, 0, err
	}
	return w.supported, w.wolopts, nil
}

// SetWoL sets iface's Wake-on-LAN options now, as ethtool -s iface wol
// does, without touching the connection. It needs root.
func SetWoL(iface string, opts uint32) error {
	w := ethtoolWolinfo{cmd: ethtoolSWOL, wolopts: opts}
	return ethtoolWol(iface, &w)
}

// WiredInterfaces lists this machine's physical wired Ethernet interfaces:
// a device behind it, no radio, and an Ethernet link type. Bridges, VPNs,
// Docker's and other virtual interfaces have no device.
func WiredInterfaces() []string {
	return wiredIn("/sys/class/net")
}

func wiredIn(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "device")); err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "wireless")); err == nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "phy80211")); err == nil {
			continue
		}
		if t, _ := os.ReadFile(filepath.Join(dir, "type")); strings.TrimSpace(string(t)) != "1" {
			continue
		}
		out = append(out, e.Name())
	}
	return out
}

// DefaultRouteIface is the interface of this machine's default route.
func DefaultRouteIface() string { return defaultRouteIface() }

// WakeupPath is iface's device's power/wakeup: whether the device may wake
// the machine at all.
func WakeupPath(iface string) string {
	return filepath.Join("/sys/class/net", iface, "device/power/wakeup")
}
