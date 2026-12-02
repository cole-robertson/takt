//go:build unix

package coord

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// Closing the lid of the machine a job runs on sends the job straight
// back to the queue, with no failure or retry counted, and it runs on
// another machine while the lid stays closed.
func TestClosingALidSendsItsRunningJobToAnotherMachine(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stops := &stopsOnWorker{}
	c.stopFn = stops.stop
	// Each worker's probe says its lid as the test set it.
	var mu sync.Mutex
	lids := map[string]bool{}
	c.probeFn = func(ctx context.Context, m model.Machine) (model.Machine, error) {
		m, err := idleProbe(ctx, m)
		mu.Lock()
		m.LidClosed = lids[m.Name]
		mu.Unlock()
		return m, err
	}
	for _, name := range []string{"laptop-a", "laptop-b"} {
		linkWorker(t, c, name, false)
	}
	c.StartLoops()

	dir := t.TempDir()
	j, err := c.Submit(model.Job{Command: twoRunsCommand(dir), Kind: "two runs", Detached: true,
		Priority: model.PriorityExplore, Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	var first model.Job
	waitFor(t, "the first run to start", 30*time.Second, func() bool {
		first, _, _ = c.store.GetJob(j.ID)
		log, _ := os.ReadFile(first.LogPath)
		return first.State == model.StateRunning && strings.Contains(string(log), "first run")
	})
	closed := first.Machine
	mu.Lock()
	lids[closed] = true
	mu.Unlock()
	c.setLid(closed, true, time.Now())

	now, _, _ := c.store.GetJob(j.ID)
	if now.State != model.StateQueued || now.Machine != "" || now.Retries != 0 || now.Requeues != 1 || now.WasteCause != "" {
		t.Fatalf("right after the lid closed: %+v", now)
	}
	if m, _, _ := c.store.GetMachine(closed); !m.LidClosed || !m.Asleep() {
		t.Fatalf("%s after its lid closed: %+v", closed, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Machine == closed || done.Retries != 0 || done.Requeues != 1 {
		t.Fatalf("after the lid closed the job should run again on another machine: %+v", done)
	}
	log, _ := os.ReadFile(done.LogPath)
	want := "takt: " + closed + "'s lid was closed; back to the queue"
	if strings.Count(string(log), want) != 1 || !strings.Contains(string(log), "second run") {
		t.Fatalf("log:\n%s", log)
	}
	events, _ := c.store.ListEvents(100)
	found := false
	for _, e := range events {
		found = found || (e.Machine == closed && strings.Contains(e.Text, "lid was closed"))
	}
	if !found {
		t.Fatalf("no event says %s's lid was closed: %+v", closed, events)
	}
}
