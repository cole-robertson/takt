package power

import (
	"context"
	"net"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Detect reports whether this Windows machine can be woken over the
// network and put to sleep (WindowsWake), from the adapter its default
// route leaves by. It only reads settings.
func Detect() *Info {
	info := &Info{}
	a, idx, guid := defaultAdapter()
	if idx > 0 {
		if iface, err := net.InterfaceByIndex(idx); err == nil {
			info.Iface = iface.Name
			info.MAC = iface.HardwareAddr.String()
			info.Broadcast = broadcastOf(iface)
		}
	}
	p := WindowsPower{StandbyNetwork: -1}
	p.S3, p.ModernStandby, p.CapsRead = sleepStates()
	if v, ok := acPowerSetting(subNone, connectivityInStandby); ok {
		p.StandbyNetwork = v
	}
	p.IdleSleepSec = -1
	if v, ok := acPowerSetting(subSleep, standbyIdle); ok {
		p.IdleSleepSec = v
	}
	if a.Name != "" && !a.Wireless {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := hidden(exec.CommandContext(ctx, "powercfg.exe", "/devicequery", "wake_armed")).Output()
		p.Armed, p.ArmedRead = string(out), err == nil
		p.MagicPacket = RegistryMagicPacket(adapterKeyword(guid, "*WakeOnMagicPacket"))
	}
	WindowsWake(info, a, p)
	return info
}

func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	return cmd
}

var (
	powrprof                  = windows.NewLazySystemDLL("powrprof.dll")
	procGetPwrCapabilities    = powrprof.NewProc("GetPwrCapabilities")
	procPowerGetActiveScheme  = powrprof.NewProc("PowerGetActiveScheme")
	procPowerReadACValueIndex = powrprof.NewProc("PowerReadACValueIndex")
)

// sleepStates reads SYSTEM_POWER_CAPABILITIES: SystemS3 is byte 5, AoAc
// (Modern Standby) byte 20. The buffer is larger than the struct's 76 bytes.
func sleepStates() (s3, modernStandby, ok bool) {
	var caps [128]byte
	if r, _, _ := procGetPwrCapabilities.Call(uintptr(unsafe.Pointer(&caps[0]))); r == 0 {
		return false, false, false
	}
	return caps[5] != 0, caps[20] != 0, true
}

// The power plan settings Takt reads: "Networking connectivity in Standby"
// (SUB_NONE, CONNECTIVITYINSTANDBY) and "Sleep after" (SUB_SLEEP,
// STANDBYIDLE, in seconds).
const (
	subNone               = "{fea3413e-7e05-4911-9a71-700331f1c294}"
	connectivityInStandby = "{f15576e8-98b7-4186-b944-eafa664402d9}"
	subSleep              = "{238c9fa8-0aad-41ed-83f4-97be242c8f20}"
	standbyIdle           = "{29f6c1db-86da-48c5-9fdb-f2b67b1f44da}"
)

// acPowerSetting reads a setting of the active power plan, on AC power,
// as any user may.
func acPowerSetting(subgroup, setting string) (int, bool) {
	sub, err1 := windows.GUIDFromString(subgroup)
	set, err2 := windows.GUIDFromString(setting)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	var scheme *windows.GUID
	if r, _, _ := procPowerGetActiveScheme.Call(0, uintptr(unsafe.Pointer(&scheme))); r != 0 || scheme == nil {
		return 0, false
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(scheme)))
	var v uint32
	if r, _, _ := procPowerReadACValueIndex.Call(0, uintptr(unsafe.Pointer(scheme)), uintptr(unsafe.Pointer(&sub)), uintptr(unsafe.Pointer(&set)), uintptr(unsafe.Pointer(&v))); r != 0 {
		return 0, false
	}
	return int(v), true
}

// netClass is the registry key of network adapters' driver settings.
const netClass = `SYSTEM\CurrentControlSet\Control\Class\{4d36e972-e325-11ce-bfc1-08002be10318}`

// adapterKeyword reads one of an adapter's standardized driver settings
// (what Get-NetAdapterAdvancedProperty shows, and
// Get-NetAdapterPowerManagement's WakeOnMagicPacket), found by the
// adapter's GUID. Unlike those cmdlets, the registry answers a user who
// isn't an administrator. ok is false when the driver has no such setting.
func adapterKeyword(guid, keyword string) (value string, ok bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, netClass, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return "", false
	}
	defer k.Close()
	subs, _ := k.ReadSubKeyNames(-1)
	for _, s := range subs {
		sk, err := registry.OpenKey(k, s, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		id, _, _ := sk.GetStringValue("NetCfgInstanceId")
		if strings.EqualFold(id, guid) {
			v, _, err := sk.GetStringValue(keyword)
			sk.Close()
			return v, err == nil
		}
		sk.Close()
	}
	return "", false
}

// defaultAdapter is the adapter that is up and has a default gateway (the
// first, in Windows' order), its interface index and its GUID.
func defaultAdapter() (WindowsAdapter, int, string) {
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
			return WindowsAdapter{}, 0, ""
		}
		for a := first; a != nil; a = a.Next {
			if a.OperStatus != windows.IfOperStatusUp || a.FirstGatewayAddress == nil {
				continue
			}
			return WindowsAdapter{
				Name:        windows.UTF16PtrToString(a.FriendlyName),
				Description: windows.UTF16PtrToString(a.Description),
				Wireless:    a.IfType == ifTypeWireless,
			}, int(a.IfIndex), windows.BytePtrToString(a.AdapterName)
		}
		return WindowsAdapter{}, 0, ""
	}
	return WindowsAdapter{}, 0, ""
}

// Virtual is "" on Windows: a Windows machine's wake settings say for
// themselves whether a magic packet reaches it.
func Virtual() string { return "" }
