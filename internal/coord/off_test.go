package coord

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A Linux box someone shut down said goodbye, and the dashboard still
// showed it asleep 30 seconds later, inviting a Wake. Its worker's goodbye
// can come just after its link drops: either way it is off, never asleep.
func TestAMachineThatShutDownIsOffNotAsleep(t *testing.T) {
	for _, byeFirst := range []bool{true, false} {
		c, _, _ := powerCoord(t)
		defer func(d time.Duration) { DozedAfter = d }(DozedAfter)
		DozedAfter = 50 * time.Millisecond
		c.probeFn = func(context.Context, model.Machine) (model.Machine, error) {
			return model.Machine{}, context.DeadlineExceeded
		}
		m := model.Machine{Name: "tower", OS: "linux", Online: true, Cores: 8, MemTotalMB: 16384,
			Features: []string{"linux"}, Power: ready(), AutoSleep: true}
		_ = c.store.UpsertMachine(m)
		bye := func() {
			c.mu.Lock()
			cur, _, _ := c.store.GetMachine(m.Name)
			cur.ShutDownAt = time.Now()
			_ = c.store.UpsertMachine(cur)
			c.mu.Unlock()
		}
		if byeFirst {
			bye()
		}
		c.linkDisconnected(m.Name)
		if !byeFirst {
			bye()
		}
		time.Sleep(4 * DozedAfter)
		cur, _, _ := c.store.GetMachine(m.Name)
		if cur.Asleep() || cur.MachineState() != model.StateOff {
			t.Fatalf("bye first %v: state %q, asleep %v", byeFirst, cur.MachineState(), cur.Asleep())
		}
		if !sched.WakeableForWork(cur) {
			t.Errorf("bye first %v: queued work no longer tries Wake-on-LAN on it", byeFirst)
		}
		r := sched.Refuse(cur, sched.Usage{}, model.Job{ID: "a"}, model.Needs{Cores: 1, MemMB: 256}, time.Now())
		if !strings.HasPrefix(r.State, "off since ") || shortState(r) != "off" {
			t.Errorf("bye first %v: refusal %q (%q)", byeFirst, r.State, shortState(r))
		}
	}
}

// Without a goodbye an idle auto-sleep machine that drops off still dozes.
func TestAMachineThatDropsOffWithoutGoodbyeStillDozes(t *testing.T) {
	c, _, _ := powerCoord(t)
	defer func(d time.Duration) { DozedAfter = d }(DozedAfter)
	DozedAfter = 10 * time.Millisecond
	c.probeFn = func(context.Context, model.Machine) (model.Machine, error) {
		return model.Machine{}, context.DeadlineExceeded
	}
	m := model.Machine{Name: "tower", OS: "linux", Online: true, Power: ready(), AutoSleep: true}
	_ = c.store.UpsertMachine(m)
	c.linkDisconnected(m.Name)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, _, _ := c.store.GetMachine(m.Name); cur.Asleep() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("it dropped off idle without a goodbye and isn't asleep")
}

// The dashboard says "off since" for it, and its Wake button doesn't
// promise what the firmware may not do.
func TestDashboardShowsAShutDownMachineOff(t *testing.T) {
	for _, want := range []string{
		"off ? `off since ${fmtHHMM(m.shut_down_at)}`",
		"Wake-on-LAN may turn it on if its firmware allows",
	} {
		if !bytes.Contains(dashboardHTML, []byte(want)) {
			t.Fatalf("dashboard lacks %q", want)
		}
	}
}

// takt capabilities names it off, and how it may come back.
func TestFleetCapabilitiesSayOff(t *testing.T) {
	fleet := mixedFleet()
	for i := range fleet {
		if fleet[i].Name == "old" {
			fleet[i].ShutDownAt = time.Now()
		}
	}
	any := capNamed(t, Capabilities(fleet), "any")
	if r := routeOn(any, "old"); r == nil || r.Reason != "off: turn it on" || !r.AskUser {
		t.Errorf("old: %+v", r)
	}
}
