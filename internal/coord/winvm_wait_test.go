package coord

import (
	"context"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A job's VM reaches the coordinator through its host's network, so the
// time its host is offline doesn't count against its boot budget: a laptop
// whose USB Ethernet reset for five minutes mid-boot failed its job with
// "didn't dial in within 6m0s" though its VM dialed in once the network
// was back. The wait still ends: the budget while the host is there, and
// WinVMHostAwayMax while it is away.
func TestAJobVMsBootBudgetPausesWhileItsHostIsOffline(t *testing.T) {
	c := leaseCoordinator(t)
	oldTick, oldAway := waitVMLinkedTick, WinVMHostAwayMax
	t.Cleanup(func() { waitVMLinkedTick, WinVMHostAwayMax = oldTick, oldAway })
	waitVMLinkedTick = 5 * time.Millisecond

	// The host is offline the whole time: the budget never runs out, the
	// away bound ends the wait.
	WinVMHostAwayMax = 150 * time.Millisecond
	start := time.Now()
	linked, away := c.waitVMLinked(context.Background(), "win-ab12cd34-r0", model.Machine{Name: "laptop"}, 50*time.Millisecond)
	if linked || away < WinVMHostAwayMax || time.Since(start) < WinVMHostAwayMax {
		t.Fatalf("linked=%v away=%s after %s", linked, away, time.Since(start))
	}

	// The host is connected: the budget alone ends it.
	linkWorker(t, c, "laptop", false)
	WinVMHostAwayMax = time.Hour
	start = time.Now()
	linked, away = c.waitVMLinked(context.Background(), "win-ab12cd34-r0", model.Machine{Name: "laptop"}, 100*time.Millisecond)
	if linked || away != 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("linked=%v away=%s after %s", linked, away, time.Since(start))
	}

	// The VM's worker dials in.
	linkWorker(t, c, "win-ab12cd34-r0", false)
	if linked, _ := c.waitVMLinked(context.Background(), "win-ab12cd34-r0", model.Machine{Name: "laptop"}, time.Second); !linked {
		t.Fatal("not linked")
	}
}
