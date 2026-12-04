package worker

import (
	"strings"
	"testing"
)

// A Windows PC whose power plan sleeps it when idle on mains power gets a
// note that says so and how to change it; one that never sleeps gets none.
func TestIdleSleepNote(t *testing.T) {
	if _, ok := idleSleepNote(0); ok {
		t.Error("a PC that never sleeps got a note")
	}
	n, ok := idleSleepNote(900)
	if !ok || !n.Info || n.Blocking {
		t.Fatalf("15 minutes: %+v", n)
	}
	if !strings.Contains(n.Detail, "after 15 minutes idle") || !strings.Contains(n.Fix, "powercfg /change standby-timeout-ac 0") {
		t.Errorf("15 minutes: %+v", n)
	}
	for secs, want := range map[uint32]string{30: "30 seconds", 60: "1 minute", 3600: "1 hour", 7200: "2 hours", 5400: "90 minutes"} {
		if got := idleWords(secs); got != want {
			t.Errorf("idleWords(%d) = %q, want %q", secs, got, want)
		}
	}
}
