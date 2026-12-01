package coord

import (
	"context"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// zenbook-windows, 2026-12-01: Takt put it to sleep at 04:52 and it went
// on answering on its link (Modern Standby doesn't start from
// SetSuspendState), while the dashboard said "asleep since 04:52". A
// machine that still answers two minutes after Takt put it to sleep never
// slept: it takes jobs again, and the event log says why.
func TestAMachineThatStillAnswersDidntSleep(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	asleep := time.Now().Add(-30 * time.Second)
	m := model.Machine{Name: "zenbook-windows", OS: "windows", Link: true, Online: true, Power: ready(), AutoSleep: true, AsleepSince: asleep}
	_ = c.store.UpsertMachine(m)
	answer := model.Machine{Name: m.Name, OS: "windows", Power: ready(),
		LastSleep: &model.SleepAttempt{At: asleep.Add(2 * time.Second), Err: "SetSuspendState: The request is not supported."}}
	c.probeFn = func(context.Context, model.Machine) (model.Machine, error) { return answer, nil }

	// Within two minutes it may still be on its way down.
	_ = c.probeRemote(m, false)
	if cur, _, _ := c.store.GetMachine(m.Name); !cur.Asleep() {
		t.Fatal("asleep for 30s, it was already called awake")
	}

	asleep = time.Now().Add(-NotAsleepAfter - time.Second)
	m.AsleepSince = asleep
	_ = c.store.UpsertMachine(m)
	answer.LastSleep.At = asleep.Add(2 * time.Second)
	_ = c.probeRemote(m, false)
	cur, _, _ := c.store.GetMachine(m.Name)
	if cur.Asleep() || !cur.Online {
		t.Fatalf("still asleep: %+v", cur)
	}
	events, _ := c.store.ListEvents(10)
	if len(events) != 1 || events[0].Kind != "sleep" ||
		events[0].Text != "zenbook-windows didn't go to sleep (the OS refused: SetSuspendState: The request is not supported.); it takes jobs again" {
		t.Fatalf("events %+v", events)
	}

	// A call that returned at once, and a worker that says nothing.
	for _, c := range []struct {
		a    *model.SleepAttempt
		want string
	}{
		{&model.SleepAttempt{At: asleep, BackAfterSec: 3}, "returned after 3s"},
		{nil, "reported no attempt"},
	} {
		if got := c.a.Describe(); !strings.Contains(got, c.want) {
			t.Errorf("%q lacks %q", got, c.want)
		}
	}
}
