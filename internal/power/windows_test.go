package power

import (
	"strings"
	"testing"
)

// zenbook-windows, 2026-12-01 (read-only): on a Realtek USB Ethernet
// adapter that powercfg arms to wake the computer, with Wake on Magic Packet
// off and Modern Standby as its only sleep, the network off in standby.
var (
	zenbookEthernet = WindowsAdapter{Name: "Ethernet", Description: "Realtek Gaming USB 2.5GbE Family Controller"}
	zenbookArmed    = "USB4 Root Router (1.0)\r\nUSB4 Root Router (1.0) (001)\r\nRealtek Gaming USB 2.5GbE Family Controller\r\n"
	zenbookPower    = WindowsPower{Armed: zenbookArmed, ArmedRead: true, MagicPacket: "Disabled", CapsRead: true, ModernStandby: true, StandbyNetwork: 0}
)

// Takt puts a Windows machine to sleep only where it has S3: Modern
// Standby can't be started by a program (zenbook-windows stayed up when
// asked), so a Modern-Standby-only machine says it can't auto-sleep.
func TestWindowsWake(t *testing.T) {
	ready := zenbookPower
	ready.MagicPacket, ready.StandbyNetwork = "Enabled", 1
	s3 := WindowsPower{Armed: zenbookArmed, ArmedRead: true, MagicPacket: "Enabled", CapsRead: true, S3: true, StandbyNetwork: -1}
	cases := []struct {
		name    string
		a       WindowsAdapter
		p       WindowsPower
		wake    bool
		why     []string
		fix     []string
		suspend bool
	}{
		{"wifi", WindowsAdapter{Name: "Wi-Fi", Description: "MediaTek Wi-Fi 7 MT7925", Wireless: true}, ready, false, []string{"over Wi-Fi (Wi-Fi)"}, []string{"Ethernet"}, false},
		{"no network", WindowsAdapter{}, ready, false, []string{"isn't connected"}, []string{"Ethernet"}, false},
		{"zenbook as it is", zenbookEthernet, zenbookPower, false,
			[]string{"Wake on Magic Packet is off on Ethernet", "Modern Standby with the network off", "needs an administrator"},
			[]string{"Enable-NetAdapterPowerManagement -Name 'Ethernet' -WakeOnMagicPacket", "CONNECTIVITYINSTANDBY 1", "powercfg /setactive SCHEME_CURRENT"}, false},
		{"not armed", zenbookEthernet, func() WindowsPower { p := ready; p.Armed = "HID Keyboard Device\r\n"; return p }(), false,
			[]string{"isn't allowed to wake"}, []string{`powercfg /deviceenablewake "Realtek Gaming USB 2.5GbE Family Controller"`}, false},
		{"armed list unreadable", zenbookEthernet, func() WindowsPower { p := ready; p.ArmedRead = false; return p }(), false, []string{"didn't say"}, []string{"none known"}, false},
		{"no magic packets", zenbookEthernet, func() WindowsPower { p := ready; p.MagicPacket = "Unsupported"; return p }(), false, []string{"can't wake on a magic packet"}, []string{"supports Wake-on-LAN"}, false},
		{"modern standby, network on", zenbookEthernet, ready, true, nil, nil, false},
		{"modern standby, managed by Windows", zenbookEthernet, func() WindowsPower { p := ready; p.StandbyNetwork = 2; return p }(), true, nil, nil, false},
		{"magic packet setting unreadable", zenbookEthernet, func() WindowsPower { p := ready; p.MagicPacket = ""; return p }(), true, nil, nil, false},
		{"S3 desktop", zenbookEthernet, s3, true, nil, nil, true},
		{"no sleep state", zenbookEthernet, func() WindowsPower { p := s3; p.S3 = false; return p }(), true, nil, nil, false},
		{"sleep states unreadable", zenbookEthernet, func() WindowsPower { p := s3; p.CapsRead = false; return p }(), true, nil, nil, false},
	}
	for _, c := range cases {
		info := &Info{}
		WindowsWake(info, c.a, c.p)
		if info.Wakeable != c.wake {
			t.Errorf("%s: wakeable %v: %+v", c.name, info.Wakeable, info)
		}
		for _, w := range c.why {
			if !strings.Contains(info.Reason, w) {
				t.Errorf("%s: reason %q lacks %q", c.name, info.Reason, w)
			}
		}
		for _, f := range c.fix {
			if !strings.Contains(info.Fix, f) {
				t.Errorf("%s: fix %q lacks %q", c.name, info.Fix, f)
			}
		}
		if !c.wake && info.Fix == "" {
			t.Errorf("%s: no fix", c.name)
		}
		if info.CanSuspend != c.suspend {
			t.Errorf("%s: can suspend %v: %+v", c.name, info.CanSuspend, info)
		}
		if !c.suspend && (info.SuspendReason == "" || info.SuspendFix == "" || !strings.Contains(info.WhyNot(), info.SuspendReason)) {
			t.Errorf("%s: no reason or fix for not sleeping: %+v", c.name, info)
		}
		if info.Ready() != (c.wake && c.suspend) {
			t.Errorf("%s: ready %v", c.name, info.Ready())
		}
	}
}

// zenbook-windows' Ethernet adapter has *WakeOnMagicPacket "0", its Wi-Fi
// card "1"; a driver without the setting says nothing.
func TestRegistryMagicPacket(t *testing.T) {
	if RegistryMagicPacket("0", true) != "Disabled" || RegistryMagicPacket("1", true) != "Enabled" || RegistryMagicPacket("", false) != "" {
		t.Fatal("magic packet setting misread")
	}
}

// A Modern-Standby-only machine sleeps by Windows' own idle timer: Takt
// can auto-sleep it when that timer is set, and says to set it when it is
// "never" (or couldn't be read).
func TestModernStandbySleepsByItsOwnTimer(t *testing.T) {
	p := zenbookPower
	p.MagicPacket, p.StandbyNetwork = "Enabled", 1 // with Carmine's fixes applied

	p.IdleSleepSec = 1800
	info := &Info{}
	WindowsWake(info, zenbookEthernet, p)
	if !info.Ready() || !info.SleepsItself || info.IdleSleepMin != 30 {
		t.Fatalf("%+v", info)
	}

	for sec, want := range map[int]string{0: "set to never when plugged in", -1: "couldn't read that timer"} {
		p.IdleSleepSec = sec
		info := &Info{}
		WindowsWake(info, zenbookEthernet, p)
		if !info.Wakeable || info.CanSuspend || info.SleepsItself || info.Ready() {
			t.Fatalf("%d: %+v", sec, info)
		}
		why := info.WhyNot()
		for _, w := range []string{"only sleep is Modern Standby", "ERROR_NOT_SUPPORTED", want} {
			if !strings.Contains(why, w) {
				t.Errorf("%d: why not %q lacks %q", sec, why, w)
			}
		}
		if sec == 0 && !strings.Contains(info.SuspendFix, "Make my device sleep after") {
			t.Errorf("fix %q", info.SuspendFix)
		}
	}
}
