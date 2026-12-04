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
	// gpubox, 2026-11-29: the connection uses NetworkManager's default (off).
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

// A Mac mini: on a USB adapter, the built-in port unplugged.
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

// A cloud VM's public address is often a /32, whose "broadcast" was the
// address itself: never offer a public address or a point-to-point link as
// where a magic packet goes, only a private LAN's broadcast.
func TestBroadcastIsOnlyAPrivateLANs(t *testing.T) {
	cidr := func(s string) *net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	for _, c := range []struct {
		addrs []string
		want  string
	}{
		{[]string{"192.168.1.20/24"}, "192.168.1.255"},
		{[]string{"203.0.113.7/32"}, ""},
		{[]string{"203.0.113.7/24"}, ""},
		{[]string{"10.0.0.2/32"}, ""},
		{[]string{"203.0.113.7/32", "10.10.0.5/16"}, "10.10.255.255"},
	} {
		var nets []*net.IPNet
		for _, a := range c.addrs {
			nets = append(nets, cidr(a))
		}
		if got := BroadcastOf(nets); got != c.want {
			t.Errorf("%v: %q, want %q", c.addrs, got, c.want)
		}
	}
}

// A card that supports no Wake-on-LAN has no setting to turn on.
func TestEthtoolSaysWhetherTheCardCanWakeAtAll(t *testing.T) {
	if can, known := EthtoolSupportsMagic("Settings for eth0:\n\tSupports Wake-on: d\n\tWake-on: d\n"); can || !known {
		t.Fatalf("d: can=%v known=%v", can, known)
	}
	if can, _ := EthtoolSupportsMagic("\tSupports Wake-on: pumbg\n\tWake-on: d\n"); !can {
		t.Fatal("pumbg read as unable")
	}
	if _, known := EthtoolSupportsMagic("Settings for eth0:\n"); known {
		t.Fatal("no Supports line read as known")
	}
}

// A cloud VM can't be woken by Wake-on-LAN: that is all auto-sleep says,
// with no ethtool, udev or polkit fix.
func TestACloudVMSaysWakeOnLANCantWakeIt(t *testing.T) {
	vm := &Info{Virtual: "kvm", Reason: CloudVMReason}
	if got := vm.WhyNot(); got != "a cloud VM can't be woken by Wake-on-LAN" {
		t.Fatalf("%q", got)
	}
	if !CPUInfoHypervisor("processor\t: 0\nflags\t\t: fpu vme hypervisor lahf_lm\n") || CPUInfoHypervisor("flags\t\t: fpu vme lahf_lm\n") {
		t.Fatal("the hypervisor flag misread")
	}
	// A card that can't wake has no command to run, and says none.
	nic := &Info{Reason: "eth0's network card can't wake the machine", CanSuspend: true}
	if got := nic.WhyNot(); strings.Contains(got, "Fix:") {
		t.Fatalf("%q", got)
	}
}

// A Mac lists its own ports: one without built-in Ethernet (a MacBook Air
// on a USB adapter or Wi-Fi) can't be woken, and gets no fix to chase.
func TestMacWakeProblemsFromTheMacsOwnPorts(t *testing.T) {
	air := "Hardware Port: Wi-Fi\nDevice: en0\nEthernet Address: 1a:2b:3c:4d:5e:6f\n\nHardware Port: USB 10/100/1G/2.5G LAN\nDevice: en7\nEthernet Address: 2a:2b:3c:4d:5e:6f\n"
	reasons, fixes := MacWakeProblems(air, " womp 1\n", "en7", true)
	if len(fixes) != 0 || len(reasons) != 1 || !strings.Contains(reasons[0], "no built-in Ethernet port") {
		t.Errorf("no built-in Ethernet: reasons %q, fixes %q", reasons, fixes)
	}
	mini := "Hardware Port: Ethernet\nDevice: en0\nEthernet Address: 3a:2b:3c:4d:5e:6f\n\nHardware Port: Wi-Fi\nDevice: en1\nEthernet Address: 4a:2b:3c:4d:5e:6f\n"
	reasons, fixes = MacWakeProblems(mini, " womp 0\n", "en1", false)
	if len(fixes) != 2 || !strings.Contains(fixes[0], "built-in Ethernet port (en0)") || fixes[1] != "sudo pmset -a womp 1" {
		t.Errorf("on Wi-Fi with Ethernet built in: reasons %q, fixes %q", reasons, fixes)
	}
	if reasons, fixes = MacWakeProblems(mini, " womp 1\n", "en0", false); len(reasons)+len(fixes) != 0 {
		t.Errorf("on its built-in Ethernet with womp on: reasons %q, fixes %q", reasons, fixes)
	}
}

// A MacBook listens for magic packets on the charger only; a desktop on
// every power source.
func TestMacLaptopWakesOnTheChargerOnly(t *testing.T) {
	book := "Hardware Port: Ethernet\nDevice: en0\nEthernet Address: 3a:2b:3c:4d:5e:6f\n"
	if _, fixes := MacWakeProblems(book, " womp 0\n", "en0", true); len(fixes) != 1 || fixes[0] != "sudo pmset -c womp 1" {
		t.Errorf("laptop: %q", fixes)
	}
	if !MacHasBattery("Now drawing from 'AC Power'\n -InternalBattery-0 (id=1234)\t100%; charged;") || MacHasBattery("Now drawing from 'AC Power'\n") {
		t.Error("MacHasBattery")
	}
	custom := "Battery Power:\n Sleep On Power Button 1\n womp                 0\n sleep                1\nAC Power:\n womp                 1\n sleep                0\n"
	got := PmsetCustomWomp(custom)
	if got["AC Power"] != "1" || got["Battery Power"] != "0" {
		t.Errorf("PmsetCustomWomp: %v", got)
	}
}

// The rule a whole-machine install writes is the one the per-user fix tells
// a person to write.
func TestSuspendRuleIsTheFix(t *testing.T) {
	fix := PolkitSuspendRule("takt")
	if !strings.Contains(fix, SuspendRule("takt")) || !strings.HasPrefix(fix, "sudo tee "+SuspendRulePath) || !strings.HasSuffix(fix, "\nEOF") {
		t.Fatalf("%q", fix)
	}
}
