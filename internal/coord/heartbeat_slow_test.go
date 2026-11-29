package coord

import (
	"context"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

func TestUnreachableProbeMarksMachineOffline(t *testing.T) {
	c, err := New(Config{
		StateDir:          t.TempDir(),
		HeartbeatInterval: 30 * time.Millisecond,
		OfflineThreshold:  60 * time.Millisecond,
		ProbeFn: func(ctx context.Context, m model.Machine) (model.Machine, error) {
			return model.Machine{}, link.ErrNotConnected
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	if err := c.AddMachine(model.Machine{Name: "gone", Link: true, OS: "linux", Arch: "amd64", Cores: 4, Online: true}); err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	c.probeAllMachines()
	c.probeAllMachines()
	m, _, _ := c.store.GetMachine("gone")
	if m.Online {
		t.Fatalf("an unreachable machine stayed online after two misses: %+v", m)
	}
}
