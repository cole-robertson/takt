//go:build linux

package sysinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/power"
)

// fakeHost is a machine with one wired card, eth0, Wake-on-LAN off and
// its device not allowed to wake it, under NetworkManager.
type fakeHost struct {
	h        powerHost
	wol      map[string]uint32
	setErr   error
	nmWol    string
	nmCalls  []string
	virtual  string
	wired    []string
	readErr  error
	wakeFile string
}

func newFakeHost(t *testing.T) *fakeHost {
	dir := t.TempDir()
	f := &fakeHost{wol: map[string]uint32{"eth0": 0}, nmWol: "default", wired: []string{"eth0"}}
	f.wakeFile = filepath.Join(dir, "wakeup")
	_ = os.WriteFile(f.wakeFile, []byte("disabled\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "polkit-1"), 0o755)
	f.h = powerHost{
		virtual: func() string { return f.virtual },
		wired:   func() []string { return f.wired },
		route:   func() string { return "eth0" },
		getWoL: func(iface string) (uint32, uint32, error) {
			if f.readErr != nil {
				return 0, 0, f.readErr
			}
			return 0x21, f.wol[iface], nil // p and g
		},
		setWoL: func(iface string, opts uint32) error {
			if f.setErr != nil {
				return f.setErr
			}
			f.wol[iface] = opts
			return nil
		},
		wakeup: func(string) string { return f.wakeFile },
		nmcli: func(args ...string) (string, error) {
			f.nmCalls = append(f.nmCalls, strings.Join(args, " "))
			switch {
			case args[0] == "-t":
				return "Wired connection 1:eth0\nlo:lo\n", nil
			case args[0] == "-g":
				return f.nmWol + "\n", nil
			case args[0] == "connection" && args[1] == "modify":
				f.nmWol = args[4]
			}
			return "", nil
		},
		polkit: filepath.Join(dir, "polkit-1"),
		rule:   filepath.Join(dir, "polkit-1", "rules.d", "50-takt-suspend.rules"),
	}
	return f
}

func testSys(t *testing.T) paths.System {
	return paths.System{Account: "takt", State: t.TempDir()}
}

// Setup writes the suspend rule for Takt's account, turns Wake-on-LAN on
// now and in NetworkManager's connection without bringing it up again, and
// lets the device wake the machine; run again it changes nothing.
func TestApplyPowerTurnsOnWakeAndSuspend(t *testing.T) {
	f := newFakeHost(t)
	sys := testSys(t)
	changed, notes := f.h.apply(sys)
	if len(notes) != 0 {
		t.Fatalf("notes: %q", notes)
	}
	if rule, _ := os.ReadFile(f.h.rule); string(rule) != power.SuspendRule("takt") {
		t.Errorf("rule: %q", rule)
	}
	if f.wol["eth0"] != power.WakeMagic {
		t.Errorf("wol %#x", f.wol["eth0"])
	}
	if w, _ := os.ReadFile(f.wakeFile); string(w) != "enabled" {
		t.Errorf("wakeup %q", w)
	}
	if f.nmWol != "magic" {
		t.Errorf("NetworkManager: %q", f.nmWol)
	}
	for _, c := range f.nmCalls {
		if strings.Contains(c, " up") || strings.Contains(c, "reapply") {
			t.Errorf("brought the connection up again: %q", c)
		}
	}
	if len(changed) != 4 {
		t.Errorf("changed: %q", changed)
	}
	rec, ok := power.ReadSetup(sys.State)
	if !ok || rec.Iface != "eth0" || rec.WolBefore == nil || *rec.WolBefore != 0 || rec.WakeupBefore != "disabled" || rec.NMWolBefore != "default" || !rec.Magic {
		t.Errorf("record: %+v", rec)
	}
	// A reboot: the driver turned it off again, repair turns it on and
	// keeps what was there before Takt.
	f.wol["eth0"] = 0
	if changed, _ := f.h.apply(sys); len(changed) != 1 || changed[0] != "Wake-on-LAN on eth0" {
		t.Errorf("after a reboot: %q", changed)
	}
	if changed, notes := f.h.apply(sys); len(changed)+len(notes) != 0 {
		t.Errorf("again: %q %q", changed, notes)
	}
	if rec, _ := power.ReadSetup(sys.State); rec.WolBefore == nil || *rec.WolBefore != 0 {
		t.Errorf("the value before Takt is lost: %+v", rec)
	}

	// Uninstall puts each back and removes the rule.
	var said []string
	f.h.revert(sys, func(s string) { said = append(said, s) })
	if _, err := os.Stat(f.h.rule); err == nil {
		t.Error("the rule stays")
	}
	if f.wol["eth0"] != 0 || f.nmWol != "default" {
		t.Errorf("not put back: wol %#x, NetworkManager %q", f.wol["eth0"], f.nmWol)
	}
	if w, _ := os.ReadFile(f.wakeFile); string(w) != "disabled" {
		t.Errorf("wakeup %q", w)
	}
	if len(said) != 4 {
		t.Errorf("said: %q", said)
	}
}

// A virtual machine, or one with no wired card, gets the suspend rule only,
// and a card whose driver has no Wake-on-LAN is left alone: never a failed
// install.
func TestApplyPowerWhereNothingWakes(t *testing.T) {
	for name, set := range map[string]func(*fakeHost){
		"vm":       func(f *fakeHost) { f.virtual = "kvm" },
		"no wired": func(f *fakeHost) { f.wired = nil },
		"no wol":   func(f *fakeHost) { f.readErr = unix.EOPNOTSUPP },
	} {
		f := newFakeHost(t)
		set(f)
		sys := testSys(t)
		changed, notes := f.h.apply(sys)
		if len(changed) != 1 || changed[0] != f.h.rule || len(notes) != 0 {
			t.Errorf("%s: changed %q, notes %q", name, changed, notes)
		}
		if _, ok := power.ReadSetup(sys.State); ok {
			t.Errorf("%s: recorded a change it didn't make", name)
		}
	}
}

// A card that refuses (Wake-on-LAN off in the firmware) is recorded, so
// the worker says so, and the install goes on.
func TestApplyPowerRecordsARefusal(t *testing.T) {
	f := newFakeHost(t)
	f.setErr = unix.EINVAL
	sys := testSys(t)
	_, notes := f.h.apply(sys)
	if len(notes) != 1 || !strings.Contains(notes[0], "firmware") {
		t.Errorf("notes: %q", notes)
	}
	if rec, _ := power.ReadSetup(sys.State); rec.Failed == "" || rec.Magic {
		t.Errorf("record: %+v", rec)
	}
}

func TestNMWolValue(t *testing.T) {
	for in, want := range map[string]string{"default\n": "default", "0x40 (magic)": "magic", "magic, unicast": "magic,unicast", "": "default"} {
		if got := nmWolValue(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
