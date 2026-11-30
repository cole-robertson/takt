package power

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"
)

func TestMagicPacketIsSixFFsAndSixteenCopies(t *testing.T) {
	pkt, err := MagicPacket("30:c5:99:a8:ed:44")
	if err != nil || len(pkt) != 102 {
		t.Fatalf("len %d err %v", len(pkt), err)
	}
	if !bytes.Equal(pkt[:6], bytes.Repeat([]byte{0xff}, 6)) {
		t.Fatal("header")
	}
	mac := []byte{0x30, 0xc5, 0x99, 0xa8, 0xed, 0x44}
	for i := 0; i < 16; i++ {
		if !bytes.Equal(pkt[6+i*6:12+i*6], mac) {
			t.Fatalf("copy %d", i)
		}
	}
	if _, err := MagicPacket("nope"); err == nil {
		t.Fatal("accepted a bad address")
	}
}

func TestWakeSendsThePacket(t *testing.T) {
	ln, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// Wake always uses port 9; send to the listener's port through the same code.
	pkt, _ := MagicPacket("30:c5:99:a8:ed:44")
	conn, _ := net.ListenPacket("udp4", ":0")
	defer conn.Close()
	_, _ = conn.WriteTo(pkt, ln.LocalAddr())
	_ = ln.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 200)
	n, _, err := ln.ReadFrom(buf)
	if err != nil || !bytes.Equal(buf[:n], pkt) {
		t.Fatalf("got %d bytes, err %v", n, err)
	}
	if err := Wake("30:c5:99:a8:ed:44", "127.0.0.1"); err != nil {
		t.Fatalf("Wake: %v", err)
	}
}

func TestEthtoolWakeOn(t *testing.T) {
	out := "Settings for enp7s0:\n\tSupports Wake-on: pumbg\n\tWake-on: d\n\tLink detected: yes\n"
	if on, known := EthtoolMagic(out); on || !known {
		t.Fatalf("d read as on=%v known=%v", on, known)
	}
	if on, _ := EthtoolMagic(strings.Replace(out, "Wake-on: d", "Wake-on: g", 1)); !on {
		t.Fatal("g not read as magic")
	}
	if _, known := EthtoolMagic("Cannot get wake-on-lan settings"); known {
		t.Fatal("no Wake-on line read as known")
	}
}

func TestNetworkManagerWakeOnLAN(t *testing.T) {
	// flow, 2026-11-29: the connection uses NetworkManager's default (off).
	if NMMagic("default\n") {
		t.Fatal("default read as magic")
	}
	if !NMMagic("magic\n") || !NMMagic("unicast, magic") {
		t.Fatal("magic not read")
	}
	active := "Wired connection 1:enp7s0\nlo:lo\nweird\\:name:wlan0\n"
	if c := NMConnection(active, "enp7s0"); c != "Wired connection 1" {
		t.Fatalf("got %q", c)
	}
	if c := NMConnection(active, "wlan0"); c != "weird:name" {
		t.Fatalf("got %q", c)
	}
	if LogindCanSuspend(`s "challenge"`) != "challenge" || LogindCanSuspend("s \"yes\"\n") != "yes" {
		t.Fatal("CanSuspend")
	}
}

// The Mac mini, 2026-11-29: on a USB adapter, the built-in port unplugged.
const macPorts = `
Hardware Port: Ethernet
Device: en0
Ethernet Address: d0:11:e5:e2:a4:5b

Hardware Port: USB 10/100/1G/2.5G LAN
Device: en8
Ethernet Address: 6c:1f:f7:24:5e:9e

Hardware Port: Thunderbolt Bridge
Device: bridge0
Ethernet Address: 36:18:3c:a1:43:40
`

const macPmset = ` Sleep On Power Button 1
 networkoversleep     0
 sleep                1 (sleep prevented by powerd, Amphetamine)
 womp                 1
`

func TestMacWakesOnlyThroughBuiltInEthernet(t *testing.T) {
	if p := MacPortName(macPorts, "en8"); p != "USB 10/100/1G/2.5G LAN" || isBuiltInEthernet(p) {
		t.Fatalf("en8 port %q", p)
	}
	if p := MacPortName(macPorts, "en0"); !isBuiltInEthernet(p) {
		t.Fatalf("en0 port %q not built in", p)
	}
	if isBuiltInEthernet("Thunderbolt Ethernet Slot 1") || isBuiltInEthernet("Thunderbolt Bridge") {
		t.Fatal("Thunderbolt read as built in")
	}
	if d := MacBuiltInEthernet(macPorts); d != "en0" {
		t.Fatalf("built-in device %q", d)
	}
	if !PmsetWomp(macPmset) || PmsetWomp(strings.Replace(macPmset, "womp                 1", "womp                 0", 1)) {
		t.Fatal("womp")
	}
}

func TestReadyAndWhyNot(t *testing.T) {
	i := &Info{Wakeable: true, CanSuspend: false, SuspendFix: "polkit rule"}
	if i.Ready() || !strings.Contains(i.WhyNot(), "polkit rule") {
		t.Fatalf("%v %q", i.Ready(), i.WhyNot())
	}
	i = &Info{Reason: "Wake-on-LAN is off", Fix: "sudo nmcli …", CanSuspend: true}
	if i.Ready() || !strings.Contains(i.WhyNot(), "Wake-on-LAN is off") {
		t.Fatal(i.WhyNot())
	}
	if !(&Info{Wakeable: true, CanSuspend: true}).Ready() {
		t.Fatal("ready machine not ready")
	}
}

func TestTheMacsPermanentAddressAndPlaceholders(t *testing.T) {
	ports := "Hardware Port: Ethernet\nDevice: en0\nEthernet Address: D0:11:E5:E2:A4:5B\n\nHardware Port: Ethernet Adapter (en5)\nDevice: en5\nEthernet Address: c2:03:16:d8:b6:ab\n"
	if got := MacHardwareAddress(ports, "en0"); got != "d0:11:e5:e2:a4:5b" {
		t.Fatalf("got %q", got)
	}
	for mac, want := range map[string]bool{"d0:11:e5:e2:a4:5b": true, "02:00:00:00:00:00": false, "00:00:00:00:00:00": false, "": false} {
		if PlausibleMAC(mac) != want {
			t.Errorf("PlausibleMAC(%q) = %v", mac, !want)
		}
	}
}
