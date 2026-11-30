package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A joined machine is online while its link is up: it goes offline when
// the link drops, and, after a coordinator restart, when it doesn't come
// back within ReconnectGrace.
func TestAMachineIsOnlineWhileItsLinkIsUp(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, name := range []string{"dropped", "gone"} {
		if err := c.AddMachine(model.Machine{Name: name, Link: true, OS: "linux", Cores: 4, Online: true}); err != nil {
			t.Fatal(err)
		}
	}
	c.linkDisconnected("dropped")
	if m, _, _ := c.store.GetMachine("dropped"); m.Online || m.OfflineSince.IsZero() {
		t.Fatalf("a dropped link left it online: %+v", m)
	}

	c.probeAllMachines()
	if m, _, _ := c.store.GetMachine("gone"); !m.Online {
		t.Fatal("offline before its worker had time to dial in again")
	}
	defer func(g time.Duration) { ReconnectGrace = g }(ReconnectGrace)
	ReconnectGrace = 0
	c.probeAllMachines()
	if m, _, _ := c.store.GetMachine("gone"); m.Online {
		t.Fatal("still online with no link past the grace")
	}
}
