package coord

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	taktssh "takt.now/takt/internal/ssh"
)

func TestSlowProbeKeepsMachineOnline(t *testing.T) {
	c, err := New(Config{
		StateDir:          t.TempDir(),
		HeartbeatInterval: 30 * time.Millisecond,
		OfflineThreshold:  60 * time.Millisecond,
		ProbeFn: func(ctx context.Context, m model.Machine) (model.Machine, error) {
			<-ctx.Done()
			return model.Machine{}, &taktssh.SlowError{Err: ctx.Err()}
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	if err := c.AddMachine(model.Machine{Name: "busy-mini", SSHHost: "busy-mini.local", OS: "darwin", Arch: "arm64", Cores: 10, Online: true}); err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	for i := 0; i < 8; i++ {
		c.probeAllMachines()
	}
	m, ok, _ := c.store.GetMachine("busy-mini")
	if !ok || !m.Online {
		t.Fatalf("a reachable but slow machine was marked offline: %+v", m)
	}
}

func TestUnreachableProbeMarksMachineOffline(t *testing.T) {
	c, err := New(Config{
		StateDir:          t.TempDir(),
		HeartbeatInterval: 30 * time.Millisecond,
		OfflineThreshold:  60 * time.Millisecond,
		ProbeFn: func(ctx context.Context, m model.Machine) (model.Machine, error) {
			return model.Machine{}, &taktssh.UnreachableError{Err: errors.New("ssh dial: connection refused")}
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	if err := c.AddMachine(model.Machine{Name: "gone", SSHHost: "gone.local", OS: "linux", Arch: "amd64", Cores: 4, Online: true}); err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	c.probeAllMachines()
	c.probeAllMachines()
	m, _, _ := c.store.GetMachine("gone")
	if m.Online {
		t.Fatalf("an unreachable machine stayed online after two misses: %+v", m)
	}
}

func TestSSHErrorKinds(t *testing.T) {
	slow := fmt.Errorf("probe x: %w", &taktssh.SlowError{Err: context.DeadlineExceeded})
	if !taktssh.IsSlow(slow) || taktssh.IsUnreachable(slow) {
		t.Fatalf("wrapped slow error misclassified")
	}
	gone := fmt.Errorf("probe x: %w", &taktssh.UnreachableError{Err: errors.New("dial")})
	if taktssh.IsSlow(gone) || !taktssh.IsUnreachable(gone) {
		t.Fatalf("wrapped unreachable error misclassified")
	}
}
