package power

import (
	"context"
	"net"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Detect reports whether this Windows machine can be woken over the
// network (WindowsWake), from the adapter its default route leaves by.
// Takt doesn't put Windows machines to sleep yet, so it can't auto-sleep.
func Detect() *Info {
	info := &Info{}
	a, idx := defaultAdapter()
	if idx > 0 {
		if iface, err := net.InterfaceByIndex(idx); err == nil {
			info.Iface = iface.Name
			info.MAC = iface.HardwareAddr.String()
			info.Broadcast = broadcastOf(iface)
		}
	}
	var armed string
	read := false
	if a.Name != "" && !a.Wireless {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "powercfg.exe", "/devicequery", "wake_armed")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
		out, err := cmd.Output()
		armed, read = string(out), err == nil
	}
	WindowsWake(info, a, armed, read)
	return info
}

// defaultAdapter is the adapter that is up and has a default gateway (the
// first, in Windows' order), and its interface index.
func defaultAdapter() (WindowsAdapter, int) {
	const ifTypeWireless = 71 // IF_TYPE_IEEE80211
	size := uint32(16 << 10)
	for range 3 {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS|windows.GAA_FLAG_SKIP_DNS_SERVER|windows.GAA_FLAG_SKIP_MULTICAST, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return WindowsAdapter{}, 0
		}
		for a := first; a != nil; a = a.Next {
			if a.OperStatus != windows.IfOperStatusUp || a.FirstGatewayAddress == nil {
				continue
			}
			return WindowsAdapter{
				Name:        windows.UTF16PtrToString(a.FriendlyName),
				Description: windows.UTF16PtrToString(a.Description),
				Wireless:    a.IfType == ifTypeWireless,
			}, int(a.IfIndex)
		}
		return WindowsAdapter{}, 0
	}
	return WindowsAdapter{}, 0
}
