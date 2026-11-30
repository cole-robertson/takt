package power

import (
	"strings"
	"testing"
)

// A Windows machine is wakeable only over Ethernet with its adapter allowed
// to wake it; Takt doesn't put Windows to sleep, so it never auto-sleeps.
func TestWindowsWake(t *testing.T) {
	eth := WindowsAdapter{Name: "Ethernet", Description: "Realtek Gaming USB 2.5GbE Family Controller"}
	armed := "HID Keyboard Device\r\nRealtek Gaming USB 2.5GbE Family Controller\r\n"
	cases := []struct {
		name  string
		a     WindowsAdapter
		armed string
		read  bool
		wake  bool
		why   string
	}{
		{"wifi", WindowsAdapter{Name: "Wi-Fi", Description: "MediaTek Wi-Fi 7 MT7925", Wireless: true}, "", false, false, "over Wi-Fi (Wi-Fi)"},
		{"no network", WindowsAdapter{}, "", false, false, "isn't connected"},
		{"ethernet, not armed", eth, "HID Keyboard Device\r\n", true, false, "isn't allowed to wake"},
		{"ethernet, unreadable", eth, "", false, false, "didn't say"},
		{"ethernet, armed", eth, armed, true, true, ""},
	}
	for _, c := range cases {
		info := &Info{}
		WindowsWake(info, c.a, c.armed, c.read)
		if info.Wakeable != c.wake || !strings.Contains(info.Reason, c.why) {
			t.Errorf("%s: %+v", c.name, info)
		}
		if info.CanSuspend || info.Ready() || info.SuspendFix == "" {
			t.Errorf("%s: Takt would put it to sleep: %+v", c.name, info)
		}
		if !c.wake && info.Fix == "" {
			t.Errorf("%s: no fix", c.name)
		}
	}
}
