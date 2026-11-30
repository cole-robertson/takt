package coord

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestReaperKeepsEveryAttemptTheCoordinatorRuns(t *testing.T) {
	var mu sync.Mutex
	got := map[string][]string{}
	c, err := New(Config{
		StateDir:     t.TempDir(),
		ReapInterval: -1,
		ReapFn: func(ctx context.Context, m model.Machine, keep []string, grace time.Duration) ([]string, error) {
			if grace < time.Minute {
				t.Errorf("grace %v is too short to cover a job dispatched after the snapshot", grace)
			}
			mu.Lock()
			got[m.Name] = append([]string(nil), keep...)
			mu.Unlock()
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	if err := c.AddMachine(model.Machine{Name: "gpubox", SSHHost: "gpubox.local", OS: "linux", Arch: "amd64", Cores: 12, Online: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.AddMachine(model.Machine{Name: "away", SSHHost: "away.local", OS: "linux", Arch: "amd64", Cores: 4, Online: false}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, j := range []model.Job{
		{ID: "20261129-020022-aaaaaaaa", State: model.StateRunning, Machine: "gpubox", Retries: 1},
		{ID: "20261129-020022-bbbbbbbb", State: model.StatePaused, Machine: "gpubox"},
		{ID: "20261129-020022-cccccccc", State: model.StateCancelled, Machine: "gpubox"},
		{ID: "20261129-020022-dddddddd", State: model.StateQueued, Machine: "", Retries: 1}, // failed over, waiting
		{ID: "20261129-020022-eeeeeeee", State: model.StateFailed, Machine: "gpubox"},
	} {
		j.Command = "true"
		j.Priority = model.PriorityCheck
		j.CreatedAt = now
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
	}
	c.reapAllMachines()

	keep := got["gpubox"]
	sort.Strings(keep)
	if strings.Join(keep, ",") != "20261129-020022-aaaaaaaa-r1,20261129-020022-bbbbbbbb-r0" {
		t.Fatalf("gpubox keep list: %v", keep)
	}
	if _, swept := got["away"]; swept {
		t.Fatalf("swept an offline machine")
	}
	if _, swept := got["local"]; !swept {
		t.Fatalf("local machine was not swept")
	}
}

func TestReaperIsOffInTests(t *testing.T) {
	if reapInterval(0) > 0 {
		t.Fatalf("the reaper must stay off in test binaries unless asked for")
	}
}

// A coordinator keeps its id across restarts (its running jobs carry it),
// and another coordinator on the machine, with a state directory of its
// own, gets a different one, so neither reaps the other's jobs.
func TestCoordinatorIDIsStablePerStateDir(t *testing.T) {
	live, other := t.TempDir(), t.TempDir()
	id := CoordinatorID(live)
	if id == "" || CoordinatorID(live) != id {
		t.Fatalf("id %q is not kept across restarts", id)
	}
	if o := CoordinatorID(other); o == "" || o == id {
		t.Fatalf("a second coordinator got id %q, the live one %q", o, id)
	}
}
