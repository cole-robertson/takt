//go:build unix

// These run jobs in place through a shell, as on the Linux and macOS
// machines Takt runs jobs on.

package coord

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// restartingWorker joins name to c as linkWorker does, but its link breaks
// in the middle of its first drops "start" calls (all of them, when drops
// is negative), before it answers: a worker restarting to update, the way
// a deploy restarts every worker. It dials in again at once each time.
// It returns how many starts it was sent, and a way to break its link now.
// wrap, when given, changes its other calls.
func restartingWorker(t *testing.T, c *Coordinator, name string, own bool, drops int, wrap ...func(map[string]link.Command)) (*atomic.Int32, func()) {
	t.Helper()
	port := serveLink(t, c)
	mint := c.tokens.mint
	if own {
		mint = c.tokens.mintCoordinator
	}
	tok, err := mint()
	if err != nil {
		t.Fatal(err)
	}
	var starts atomic.Int32
	var mu sync.Mutex
	var breakLink context.CancelFunc
	var linkGone chan struct{} // closed once the current link's connection is
	calls := testWorkerCalls(name)
	start := calls["start"]
	calls["start"] = func(ctx context.Context, args []string, in io.Reader, out io.Writer) (any, error) {
		if n := int(starts.Add(1)); drops < 0 || n <= drops {
			mu.Lock()
			breakLink()
			gone := linkGone
			mu.Unlock()
			// Answer only once the connection is closed. The cancelled
			// context alone races the close, and the answer could still
			// reach the coordinator as a start that failed of its own accord.
			<-gone
			return nil, errors.New("this answer never reaches the coordinator")
		}
		return start(ctx, args, in, out)
	}
	for _, w := range wrap {
		w(calls)
	}
	outer, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	cfg := link.WorkerConfig{URL: "https://127.0.0.1:" + port, Token: tok, Pin: c.linkPin, Name: name}
	hello := link.Hello{Machine: name, Version: model.BuildVersion, OS: runtime.GOOS, Arch: runtime.GOARCH}
	go func() {
		for outer.Err() == nil {
			ctx, cancel := context.WithCancel(outer)
			gone := make(chan struct{})
			mu.Lock()
			breakLink, linkGone = cancel, gone
			mu.Unlock()
			_ = link.Serve(ctx, cfg, hello, link.Handler(calls), func(string, ...any) {})
			cancel()
			close(gone)
		}
	}()
	waitFor(t, name+" to come online", 10*time.Second, func() bool {
		m, ok, _ := c.store.GetMachine(name)
		return ok && m.Online && c.hub.Connected(name)
	})
	return &starts, func() {
		mu.Lock()
		breakLink()
		mu.Unlock()
	}
}

// A --here job dispatched as its machine's worker restarts (the link breaks
// before the start answers) never started: it goes back to the queue under
// its own id, uses up no retry, waits for the machine to reconnect, and
// runs once it has. It isn't lost.
func TestAJobStartedOverABreakingLinkWaitsForItToReconnectAndRuns(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.probeFn = idleProbe
	starts, _ := restartingWorker(t, c, "workstation", true, 1)
	c.StartLoops()

	j, err := c.Submit(model.Job{Command: "echo ran here", Here: true, WorkDir: t.TempDir(), Detached: true,
		Needs: model.Needs{Cores: 1, MemMB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Machine != "workstation" || done.Retries != 0 || done.Requeues != 1 ||
		done.LinkRequeues != 1 || done.LinkWait != "" || done.WasteCause != "" || done.Reason != "" {
		t.Fatalf("the job should run on workstation once it reconnected, no retry used: %+v", done)
	}
	if n := starts.Load(); n != 2 {
		t.Fatalf("started %d times, want 2 (the broken start, then the run)", n)
	}
	log, _ := os.ReadFile(done.LogPath)
	if !strings.Contains(string(log), "takt: the link to workstation failed as the job was starting") ||
		!strings.Contains(string(log), "goes back to the queue until workstation reconnects") || !strings.Contains(string(log), "ran here") {
		t.Fatalf("log:\n%s", log)
	}
}

// The start that broke may have reached the worker and left a run there
// (a dev server holding its port, as when a worker restarts just as a job
// moved from a per-user install runs again): before it starts the job
// again there, Takt stops that run, so the two never overlap.
func TestAStartOverABreakingLinkStopsWhatItLeftBeforeRunningAgain(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.probeFn = idleProbe
	var mu sync.Mutex
	var seen []string
	record := func(calls map[string]link.Command) {
		for _, name := range []string{"start", "stop"} {
			next := calls[name]
			calls[name] = func(ctx context.Context, args []string, in io.Reader, out io.Writer) (any, error) {
				mu.Lock()
				seen = append(seen, name)
				mu.Unlock()
				if name == "stop" {
					return nil, nil // nothing of this machine's to stop
				}
				return next(ctx, args, in, out)
			}
		}
	}
	restartingWorker(t, c, "workstation", true, 1, record)
	c.StartLoops()

	j, err := c.Submit(model.Job{Command: "echo ran here", Here: true, WorkDir: t.TempDir(), Detached: true,
		Needs: model.Needs{Cores: 1, MemMB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone {
		t.Fatalf("the job should run once it reconnected: %+v", done)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(seen, " "); got != "start stop start" {
		t.Fatalf("calls %q, want the broken start, a stop of what it left, then the run", got)
	}
}

// Back in the queue for a link that broke, the job says it waits for that
// machine to reconnect, not that the machine is busy or gone.
func TestAJobBackForABrokenLinkWaitsForItsMachineToReconnect(t *testing.T) {
	j := model.Job{ID: "20261202-002136-7c20f075", State: model.StateQueued, LinkWait: "workstation",
		Reason: "waits for workstation to reconnect (its link failed as the job was starting: workstation: http2: client conn not usable)"}
	offline := []model.MachineStatus{{Machine: model.Machine{Name: "workstation", Cores: 24, MemTotalMB: 60000}}}
	w := waitWordsFor(j, offline, nil, "", nil, false, time.Now())
	if w.short != "Waits for workstation to reconnect" || w.why != j.Reason {
		t.Fatalf("got %+v", w)
	}
	online := []model.MachineStatus{{Machine: model.Machine{Name: "workstation", Online: true, Cores: 24, MemTotalMB: 60000}}}
	if w := waitWordsFor(j, online, nil, "", nil, false, time.Now()); strings.Contains(w.short, "reconnect") {
		t.Fatalf("back online, it still waits for a reconnect: %+v", w)
	}
}

// A job that started and then lost its link (its worker restarting) is no
// start that failed: it keeps running on its machine, and Takt attaches to
// it again once the worker reconnects. It isn't sent back to the queue.
func TestAJobThatStartedKeepsRunningThroughALinkDrop(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.probeFn = idleProbe
	starts, breakLink := restartingWorker(t, c, "workstation", true, 0)
	c.StartLoops()

	dir := t.TempDir()
	goOn := filepath.Join(dir, "go-on")
	j, err := c.Submit(model.Job{Command: "echo first half; while [ ! -f " + goOn + " ]; do sleep 0.1; done; echo second half",
		Here: true, WorkDir: dir, Detached: true, Needs: model.Needs{Cores: 1, MemMB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the job to start", 30*time.Second, func() bool {
		got, _, _ := c.store.GetJob(j.ID)
		log, _ := os.ReadFile(got.LogPath)
		return got.State == model.StateRunning && strings.Contains(string(log), "first half")
	})
	breakLink()
	waitFor(t, "the link to drop and come back", 10*time.Second, func() bool {
		got, _, _ := c.store.GetJob(j.ID)
		log, _ := os.ReadFile(got.LogPath)
		return strings.Contains(string(log), "the link to workstation dropped") && c.hub.Connected("workstation")
	})
	if err := os.WriteFile(goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Requeues != 0 || done.LinkRequeues != 0 || done.Retries != 0 {
		t.Fatalf("the job should finish on its first attempt: %+v", done)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d times, want 1", n)
	}
	log, _ := os.ReadFile(done.LogPath)
	if strings.Count(string(log), "first half") != 1 || !strings.Contains(string(log), "second half") {
		t.Fatalf("log:\n%s", log)
	}
}

// A link that breaks at every start can't hold a job forever: past
// LinkStartRequeues trips back to the queue, it is lost, saying why.
func TestAJobWhoseLinkBreaksAtEveryStartIsLostAfterTheCap(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.probeFn = idleProbe
	starts, _ := restartingWorker(t, c, "workstation", true, -1)
	c.StartLoops()

	j, err := c.Submit(model.Job{Command: "echo never", Here: true, WorkDir: t.TempDir(), Detached: true,
		Needs: model.Needs{Cores: 1, MemMB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateLost || done.WasteCause != "infra" || done.Retries != 0 || done.LinkRequeues != LinkStartRequeues ||
		!strings.Contains(done.Reason, "the link to workstation failed 4 times as the job was starting, so it never started") {
		t.Fatalf("got %+v", done)
	}
	if n := starts.Load(); int(n) != LinkStartRequeues+1 {
		log, _ := os.ReadFile(done.LogPath)
		t.Fatalf("started %d times, want %d\nlog:\n%s", n, LinkStartRequeues+1, log)
	}
}
