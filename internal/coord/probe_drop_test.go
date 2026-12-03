package coord

import (
	"context"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A probe whose answer lands after its machine's link dropped doesn't bring
// the machine back online: the scheduler would send jobs to a machine with
// no link, and each would fail to start (a job on a flaky link was lost
// before its starts ran out). A probe asked after the drop, over a link
// that came back, does.
func TestAProbeAnsweredBeforeTheLinkDroppedLeavesTheMachineOffline(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var asked, answer chan struct{}
	c.probeFn = func(ctx context.Context, m model.Machine) (model.Machine, error) {
		close(asked)
		<-answer
		return idleProbe(ctx, m)
	}
	for _, online := range []bool{true, false} { // the drop marks it offline, or it already was
		_ = c.store.UpsertMachine(model.Machine{Name: "workstation", Online: online, Cores: 8})
		m, _, _ := c.store.GetMachine("workstation")
		asked, answer = make(chan struct{}), make(chan struct{})
		done := make(chan struct{})
		go func() { _ = c.probeRemote(m, false); close(done) }()
		<-asked
		c.markOffline("workstation") // its link drops while the answer is on its way
		close(answer)
		<-done
		if got, _, _ := c.store.GetMachine("workstation"); got.Online || got.OfflineSince.IsZero() || got.LastProbeAt.IsZero() {
			t.Fatalf("online %v before: a probe answered across the drop brought it back online: %+v", online, got)
		}
	}

	// The probe loop saw the link up, and its probe only went out once the
	// link had dropped: the drop still wins.
	c.probeFn = idleProbe
	_ = c.store.UpsertMachine(model.Machine{Name: "workstation", Online: true, Cores: 8})
	m, _, _ := c.store.GetMachine("workstation")
	seenUp := time.Now()
	c.markOffline("workstation")
	if err := c.probeRemoteSince(m, false, seenUp); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := c.store.GetMachine("workstation"); got.Online {
		t.Fatalf("a probe sent for a link seen up before the drop brought it back online: %+v", got)
	}

	// The link is back, and a probe asked over it answers.
	m, _, _ = c.store.GetMachine("workstation")
	if err := c.probeRemote(m, false); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := c.store.GetMachine("workstation"); !got.Online || !got.OfflineSince.IsZero() {
		t.Fatalf("a probe after the drop should bring it online: %+v", got)
	}
}
