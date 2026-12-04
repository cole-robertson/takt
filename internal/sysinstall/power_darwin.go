//go:build darwin

package sysinstall

import (
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/power"
)

// pmsetFlags are pmset's flags for each power source pmset -g custom lists.
var pmsetFlags = map[string]string{"AC Power": "-c", "Battery Power": "-b", "UPS Power": "-u"}

// macPower is what the power setup reads; tests replace it.
type macPower struct {
	virtual func() string
	ports   func() string // networksetup -listallhardwareports
	batt    func() string // pmset -g batt
	custom  func() string // pmset -g custom
	pmset   func(args ...string) error
}

var mac = macPower{
	virtual: power.Virtual,
	ports:   func() string { return cmdOut("networksetup", "-listallhardwareports") },
	batt:    func() string { return cmdOut("pmset", "-g", "batt") },
	custom:  func() string { return cmdOut("pmset", "-g", "custom") },
	pmset: func(args ...string) error {
		if out, err := exec.Command("pmset", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("pmset %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	},
}

func cmdOut(name string, args ...string) string {
	out, _ := exec.Command(name, args...).Output()
	return string(out)
}

// PowerPlan is the install plan's line for what the power setup does
// here: a Mac wakes over the network only through built-in Ethernet, so
// one without it gets nothing.
func PowerPlan() string {
	if mac.virtual() != "" || power.MacBuiltInEthernet(mac.ports()) == "" {
		return ""
	}
	if power.MacHasBattery(mac.batt()) {
		return `let this Mac be woken over the network while on its charger ("Wake for network access"), so Takt can sleep it when idle (auto-sleep, off until you turn it on)`
	}
	return `let this Mac be woken over the network ("Wake for network access"), so Takt can sleep it when idle (auto-sleep, off until you turn it on)`
}

// applyPower turns on "Wake for network access" on a Mac with built-in
// Ethernet, the only port a magic packet wakes a Mac through: on the
// charger only on a laptop, so it doesn't drain the battery listening.
// pmset sleepnow needs no permission, so there is nothing else to set. It
// records what it found first (power.Setup), so takt uninstall puts it
// back. Never on the coordinator's machine, which never sleeps.
func applyPower(sys paths.System) (changed, notes []string) {
	return mac.apply(sys)
}

func (m macPower) apply(sys paths.System) (changed, notes []string) {
	if m.virtual() != "" || power.MacBuiltInEthernet(m.ports()) == "" {
		return nil, nil
	}
	laptop := power.MacHasBattery(m.batt())
	cur := power.PmsetCustomWomp(m.custom())
	need := false
	for source, v := range cur {
		if v != "1" && (source == "AC Power" || !laptop) {
			need = true
		}
	}
	if len(cur) == 0 {
		need = true // pmset listed nothing: set it, and record nothing to put back
	}
	if !need {
		return nil, nil
	}
	rec, _ := power.ReadSetup(sys.State)
	if rec.WompBefore == nil && len(cur) > 0 {
		rec.WompBefore = cur
		if err := power.WriteSetup(sys.State, rec); err != nil {
			notes = append(notes, "couldn't record the power settings Takt changed: "+err.Error())
		}
	}
	if err := m.pmset(power.PmsetWompScope(laptop), "womp", "1"); err != nil {
		return nil, append(notes, "couldn't turn on Wake for network access: "+err.Error())
	}
	return []string{`"Wake for network access"`}, notes
}

// revertPower puts "Wake for network access" back as applyPower found it,
// for takt uninstall.
func revertPower(sys paths.System, out func(string)) {
	mac.revert(sys, out)
}

func (m macPower) revert(sys paths.System, out func(string)) {
	rec, ok := power.ReadSetup(sys.State)
	if !ok || len(rec.WompBefore) == 0 {
		return
	}
	sources := make([]string, 0, len(rec.WompBefore))
	for s := range rec.WompBefore {
		sources = append(sources, s)
	}
	sort.Strings(sources)
	for _, s := range sources {
		flag, ok := pmsetFlags[s]
		if !ok {
			continue
		}
		if err := m.pmset(flag, "womp", rec.WompBefore[s]); err != nil {
			out(fmt.Sprintf("Wake for network access stays as Takt set it on %s: %v", s, err))
			continue
		}
		out(fmt.Sprintf("put Wake for network access on %s back to %s", s, rec.WompBefore[s]))
	}
}
