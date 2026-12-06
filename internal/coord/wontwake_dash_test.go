package coord

import (
	"bytes"
	"testing"
)

// A machine Takt gave up waking shows no Wake button, and says why.
func TestDashboardHidesWakeOnAMachineThatWontWake(t *testing.T) {
	for _, want := range []string{"(asleep || off) && (m.wake_failures || 0) >= 3", "· won't wake</span>"} {
		if !bytes.Contains(dashboardHTML, []byte(want)) {
			t.Fatalf("dashboard lacks %q", want)
		}
	}
}

// A machine whose lid is closed shows no Wake button, and says so.
func TestDashboardShowsALidClosedMachineAsleep(t *testing.T) {
	for _, want := range []string{"if (asleep && m.lid_closed) {", "(lid closed)</span>", "asleep${m.lid_closed ? ' (lid closed)' : ''}"} {
		if !bytes.Contains(dashboardHTML, []byte(want)) {
			t.Fatalf("dashboard lacks %q", want)
		}
	}
}

// A machine Takt gave up waking is on the needs-you list only while a job
// waits for it: one turned off on purpose, with nothing waiting, is not.
func TestDashboardAsksToTurnOnOnlyAnAwaitedMachine(t *testing.T) {
	for _, want := range []string{"queued.flatMap(j => j.waits_on || [])", "if (!awaited.has(m.name)) return;", "needsYou(machines, st.queued || [])"} {
		if !bytes.Contains(dashboardHTML, []byte(want)) {
			t.Fatalf("dashboard lacks %q", want)
		}
	}
}
