//go:build darwin

package sysinstall

import (
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/power"
)

const miniPorts = "Hardware Port: Ethernet\nDevice: en0\nEthernet Address: 3a:2b:3c:4d:5e:6f\n"

// A Mac with built-in Ethernet gets "Wake for network access": on the
// charger only on a laptop, everywhere on a desktop; uninstall puts back
// what it found. A Mac without built-in Ethernet, or a VM, is left alone.
func TestMacPowerSetup(t *testing.T) {
	for _, c := range []struct {
		name, ports, batt, custom string
		wantFlag                  string
	}{
		{"desktop", miniPorts, "Now drawing from 'AC Power'\n", "AC Power:\n womp 0\n", "-a"},
		{"laptop", miniPorts, " -InternalBattery-0 (id=1)\t100%", "Battery Power:\n womp 0\nAC Power:\n womp 0\n", "-c"},
		{"no ethernet", "Hardware Port: Wi-Fi\nDevice: en0\n", "", "AC Power:\n womp 0\n", ""},
	} {
		var calls []string
		m := macPower{
			virtual: func() string { return "" },
			ports:   func() string { return c.ports },
			batt:    func() string { return c.batt },
			custom:  func() string { return c.custom },
			pmset:   func(args ...string) error { calls = append(calls, strings.Join(args, " ")); return nil },
		}
		sys := paths.System{State: t.TempDir()}
		m.apply(sys)
		if c.wantFlag == "" {
			if len(calls) != 0 {
				t.Errorf("%s: %q", c.name, calls)
			}
			continue
		}
		if len(calls) != 1 || calls[0] != c.wantFlag+" womp 1" {
			t.Errorf("%s: %q", c.name, calls)
		}
		calls = nil
		m.revert(sys, func(string) {})
		if rec, _ := power.ReadSetup(sys.State); len(rec.WompBefore) == 0 || len(calls) != len(rec.WompBefore) || !strings.HasSuffix(calls[0], "womp 0") {
			t.Errorf("%s: put back %q", c.name, calls)
		}
	}
}
