//go:build unix

package coord

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A machine whose link drops without a word (it slept without saying so,
// or lost its network) keeps its job for LinkReattachWait, which status
// says, and then the job goes back to the queue, with no failure or retry
// counted, and runs on another machine.
func TestAJobWhoseMachineStaysOfflineRunsElsewhere(t *testing.T) {
	hostJobs(t)
	old := LinkReattachWait
	LinkReattachWait = 10 * time.Second // longer than the hub takes to see the drop (link.PingEvery)
	defer func() { LinkReattachWait = old }()
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stops := &stopsOnWorker{}
	c.stopFn = stops.stop
	c.probeFn = idleProbe
	drop := map[string]context.CancelFunc{}
	for _, name := range []string{"laptop-a", "laptop-b"} {
		drop[name] = linkWorkerCalls(t, c, name, false, testWorkerCalls(name))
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
	gone := first.Machine
	drop[gone]()

	saw := ""
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		st, _ := c.Status()
		i := slices.IndexFunc(st.Running, func(r model.Job) bool { return r.ID == j.ID })
		if i >= 0 && strings.HasPrefix(st.Running[i].WaitReason, gone+" went offline at ") {
			break
		}
		m, _, _ := c.store.GetMachine(gone)
		cur, _, _ := c.store.GetJob(j.ID)
		saw = fmt.Sprintf("job %s on %s (%q); %s online %v, linked %v", cur.State, cur.Machine, cur.Reason, gone, m.Online, c.hub.Connected(gone))
		if time.Now().After(deadline) {
			t.Fatalf("status never said the job waits for %s: %s", gone, saw)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Machine == gone || done.Retries != 0 || done.Requeues != 1 || done.WasteCause != "" {
		t.Fatalf("the job should run again on another machine: %+v", done)
	}
	if !slices.Contains(stops.list(), gone+":"+j.ID) {
		t.Fatalf("its run on %s wasn't stopped: %v", gone, stops.list())
	}
	log, _ := os.ReadFile(done.LogPath)
	if strings.Count(string(log), "takt: "+gone+" went offline and didn't reconnect; back to the queue to run elsewhere") != 1 || !strings.Contains(string(log), "second run") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestOfflineRunWordsSayWhenTheJobGoesBack(t *testing.T) {
	since := time.Date(2026, 12, 3, 21, 36, 0, 0, time.Local)
	m := model.Machine{Name: "laptop", OfflineSince: since}
	if got, want := offlineRunWords(m, since.Add(time.Second)), "laptop went offline at 21:36; back to the queue at "+since.Add(LinkReattachWait).Format("15:04")+" unless it reconnects"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, want := offlineRunWords(m, since.Add(LinkReattachWait)), "laptop went offline at 21:36; going back to the queue"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
