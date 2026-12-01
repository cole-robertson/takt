package coord

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A coordinator that turns a submit down answers with its reason, which
// is a refusal, never "unreachable": takt run must not run the job in
// place over it. Only a coordinator nobody answers for is unreachable.
func TestRefusalIsNotUnreachable(t *testing.T) {
	stateDir := socketDir(t)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)

	_, err = NewClient(stateDir).Submit(ctx, model.Job{Command: "true", PinMachine: "nowhere", Needs: model.Needs{Cores: 1, MemMB: 64}})
	var refused *RefusedError
	if err == nil || !errors.As(err, &refused) || refused.Status < 400 {
		t.Fatalf("a job pinned to a machine that doesn't exist: %v", err)
	}
	if Unreachable(err) {
		t.Fatalf("a refusal read as unreachable: %v", err)
	}
	if !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("the refusal lost the coordinator's reason: %v", err)
	}

	_, err = NewClient(t.TempDir()).Submit(context.Background(), model.Job{Command: "true"})
	var unreachable *UnreachableError
	if !errors.As(err, &unreachable) || !Unreachable(err) {
		t.Fatalf("no coordinator listening: %v", err)
	}
}
