//go:build linux

package sysinstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/power"
)

// powerHost is what the power setup reads and changes; tests replace it.
type powerHost struct {
	virtual func() string
	wired   func() []string
	route   func() string
	getWoL  func(iface string) (supported, on uint32, err error)
	setWoL  func(iface string, opts uint32) error
	wakeup  func(iface string) string // its device's power/wakeup file
	nmcli   func(args ...string) (string, error)
	polkit  string // polkit's folder: no rule without it
	rule    string // the suspend rule
}

var host = powerHost{
	virtual: power.Virtual,
	wired:   power.WiredInterfaces,
	route:   power.DefaultRouteIface,
	getWoL:  power.GetWoL,
	setWoL:  power.SetWoL,
	wakeup:  power.WakeupPath,
	nmcli: func(args ...string) (string, error) {
		if _, err := exec.LookPath("nmcli"); err != nil {
			return "", err
		}
		out, err := exec.Command("nmcli", args...).CombinedOutput()
		return string(out), err
	},
	polkit: "/etc/polkit-1",
	rule:   power.SuspendRulePath,
}

// PowerPlan is the install plan's line for what the power setup does
// here, before anyone types a password.
func PowerPlan() string {
	if host.virtual() == "" && len(host.wired()) > 0 {
		return "let this machine be woken over the network and put to sleep when idle (auto-sleep, off until you turn it on)"
	}
	return "a rule that lets Takt put this machine to sleep"
}

// applyPower makes it possible for Takt to sleep this machine and wake it
// for work: the polkit rule that lets its worker suspend it without a
// password, and Wake-on-LAN (magic packets) on the wired card that reaches
// the LAN, now and from every boot: NetworkManager's connection keeps it
// where NetworkManager runs the card (modified, never brought up again,
// which would drop the network under a join over SSH), and repair sets it
// again at every start of the worker everywhere else. Auto-sleep itself
// stays off. Never on the coordinator's machine, which never sleeps; a
// virtual machine, or one with no wired card that can wake it, gets the
// rule only. What it finds first is recorded (power.Setup), so takt
// uninstall puts it back.
func applyPower(sys paths.System) (changed, notes []string) {
	return host.apply(sys)
}

func (h powerHost) apply(sys paths.System) (changed, notes []string) {
	if _, err := os.Stat(h.polkit); err == nil {
		want := []byte(power.SuspendRule(sys.Account))
		if !holdsExactly(h.rule, want) {
			_ = os.MkdirAll(filepath.Dir(h.rule), 0o755)
			if err := os.WriteFile(h.rule, want, 0o644); err != nil {
				notes = append(notes, fmt.Sprintf("couldn't write %s, so Takt can't put this machine to sleep: %v", h.rule, err))
			} else {
				changed = append(changed, h.rule)
			}
		}
	}
	if h.virtual() != "" {
		return changed, notes
	}
	iface := h.pick()
	if iface == "" {
		return changed, notes
	}
	rec, _ := power.ReadSetup(sys.State)
	if rec.Iface != iface {
		rec = power.Setup{Iface: iface}
	}
	supported, on, err := h.getWoL(iface)
	switch {
	case errors.Is(err, unix.EOPNOTSUPP):
		return changed, notes // its driver has no Wake-on-LAN: the worker says so
	case err != nil:
		rec.Magic, rec.Failed = false, err.Error()
		notes = append(notes, fmt.Sprintf("couldn't read Wake-on-LAN on %s: %v", iface, err))
	case supported&power.WakeMagic == 0:
		return changed, notes
	case on&power.WakeMagic == 0:
		if rec.WolBefore == nil {
			rec.WolBefore = &on
		}
		if err := h.setWoL(iface, power.WakeMagic); err != nil {
			rec.Magic, rec.Failed = false, err.Error()
			notes = append(notes, fmt.Sprintf("couldn't turn on Wake-on-LAN on %s (%v): it may be off in the machine's firmware", iface, err))
		} else {
			rec.Magic, rec.Failed = true, ""
			changed = append(changed, "Wake-on-LAN on "+iface)
		}
	default:
		rec.Magic, rec.Failed = true, ""
	}
	if path := h.wakeup(iface); path != "" {
		if cur, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(cur)) != "enabled" {
			if rec.WakeupBefore == "" {
				rec.WakeupBefore = strings.TrimSpace(string(cur))
			}
			if err := os.WriteFile(path, []byte("enabled"), 0o644); err != nil {
				notes = append(notes, fmt.Sprintf("couldn't let %s wake the machine: %v", iface, err))
			} else {
				changed = append(changed, path)
			}
		}
	}
	if out, err := h.nmcli("-t", "-f", "NAME,DEVICE", "connection", "show", "--active"); err == nil {
		if conn := power.NMConnection(out, iface); conn != "" {
			cur, err := h.nmcli("-g", "802-3-ethernet.wake-on-lan", "connection", "show", conn)
			if err == nil && !power.NMMagic(cur) {
				if rec.NMConnection != conn {
					rec.NMConnection, rec.NMWolBefore = conn, nmWolValue(cur)
				}
				// Modified only: brought up again, it would drop the network.
				if out, err := h.nmcli("connection", "modify", conn, "802-3-ethernet.wake-on-lan", "magic"); err != nil {
					notes = append(notes, fmt.Sprintf("couldn't keep Wake-on-LAN on in NetworkManager's connection %s: %s", conn, strings.TrimSpace(out)))
				} else {
					changed = append(changed, "Wake-on-LAN in NetworkManager's connection "+conn)
				}
			}
		}
	}
	if old, ok := power.ReadSetup(sys.State); !ok || !sameSetup(old, rec) {
		if err := power.WriteSetup(sys.State, rec); err != nil {
			notes = append(notes, "couldn't record the power settings Takt changed: "+err.Error())
		}
	}
	return changed, notes
}

// pick is the wired card to wake the machine through: the one its default
// route takes, else the first that can wake on a magic packet.
func (h powerHost) pick() string {
	wired := h.wired()
	if r := h.route(); r != "" && slices.Contains(wired, r) {
		return r
	}
	for _, w := range wired {
		if supported, _, err := h.getWoL(w); err == nil && supported&power.WakeMagic != 0 {
			return w
		}
	}
	return ""
}

func sameSetup(a, b power.Setup) bool {
	if (a.WolBefore == nil) != (b.WolBefore == nil) || a.WolBefore != nil && *a.WolBefore != *b.WolBefore {
		return false
	}
	a.WolBefore, b.WolBefore = nil, nil
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// nmWolValue is nmcli's wake-on-lan value as modify takes it back:
// "default", "magic,unicast", never its "0x40 (magic)" decoration.
func nmWolValue(out string) string {
	var flags []string
	for _, f := range strings.FieldsFunc(strings.TrimSpace(out), func(r rune) bool { return r == ',' || r == ' ' || r == '|' || r == '(' || r == ')' }) {
		if !strings.HasPrefix(f, "0x") {
			flags = append(flags, f)
		}
	}
	if len(flags) == 0 {
		return "default"
	}
	return strings.Join(flags, ",")
}

// revertPower undoes applyPower, for takt uninstall: the rule goes, and
// each setting it changed goes back to what it found.
func revertPower(sys paths.System, out func(string)) {
	host.revert(sys, out)
}

func (h powerHost) revert(sys paths.System, out func(string)) {
	if err := os.Remove(h.rule); err == nil {
		out("removed " + h.rule)
	}
	rec, ok := power.ReadSetup(sys.State)
	if !ok || rec.Iface == "" {
		return
	}
	if rec.NMConnection != "" {
		if o, err := h.nmcli("connection", "modify", rec.NMConnection, "802-3-ethernet.wake-on-lan", rec.NMWolBefore); err != nil {
			out(fmt.Sprintf("Wake-on-LAN stays on in NetworkManager's connection %s: putting back %s failed: %s", rec.NMConnection, rec.NMWolBefore, strings.TrimSpace(o)))
		} else {
			out(fmt.Sprintf("put Wake-on-LAN in NetworkManager's connection %s back to %s", rec.NMConnection, rec.NMWolBefore))
		}
	}
	if rec.WolBefore != nil {
		if err := h.setWoL(rec.Iface, *rec.WolBefore); err != nil {
			out(fmt.Sprintf("Wake-on-LAN stays on on %s: putting it back failed: %v", rec.Iface, err))
		} else {
			out("put Wake-on-LAN on " + rec.Iface + " back as it was")
		}
	}
	if rec.WakeupBefore != "" {
		if path := h.wakeup(rec.Iface); path != "" {
			if err := os.WriteFile(path, []byte(rec.WakeupBefore), 0o644); err == nil {
				out(fmt.Sprintf("put %s back to %s", path, rec.WakeupBefore))
			}
		}
	}
}
