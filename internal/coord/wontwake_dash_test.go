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
