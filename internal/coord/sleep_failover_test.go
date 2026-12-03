//go:build unix

package coord

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// A worker says its machine is about to sleep, and woke, over HTTPS with
// its token: it shows asleep, then takes jobs again.
func TestAWorkerReportsItsSleepOverHTTPS(t *testing.T) {
	c, cfg := remoteFleet(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12})
	if u, err := worker.ReportSleep(cfg, true); err != nil || u == "" {
		t.Fatalf("report the sleep: %q %v", u, err)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); !m.Asleep() || m.LidClosed || m.MachineState() != model.StateAsleep {
		t.Fatalf("about to sleep: %+v", m)
	}
	if _, err := worker.ReportSleep(cfg, false); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); m.Asleep() {
		t.Fatalf("after it woke: %+v", m)
	}
	bad := cfg
	bad.Token = "nope"
	if _, err := worker.ReportSleep(bad, true); err == nil {
		t.Fatal("an unknown token reported a sleep")
	}
}

// A machine about to sleep sends the job running there straight back to
// the queue, with no failure or retry counted, and it runs on another
// machine meanwhile.
func TestGoingToSleepSendsItsRunningJobToAnotherMachine(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stops := &stopsOnWorker{}
	c.stopFn = stops.stop
	c.probeFn = idleProbe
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
	sleeper := first.Machine
	c.setAsleep(sleeper, true, time.Now())

	note := sleeper + " went to sleep; back to the queue to run elsewhere"
	now, _, _ := c.store.GetJob(j.ID)
	if now.State != model.StateQueued || now.Machine != "" || now.Retries != 0 || now.Requeues != 1 || now.WasteCause != "" || now.Reason != note {
		t.Fatalf("right after %s said it sleeps: %+v", sleeper, now)
	}
	if m, _, _ := c.store.GetMachine(sleeper); !m.Asleep() || m.LidClosed {
		t.Fatalf("%s about to sleep: %+v", sleeper, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Machine == sleeper || done.Retries != 0 || done.Requeues != 1 {
		t.Fatalf("the job should run again on another machine: %+v", done)
	}
	if !slices.Contains(stops.list(), sleeper+":"+j.ID) {
		t.Fatalf("its run on %s wasn't stopped: %v", sleeper, stops.list())
	}
	log, _ := os.ReadFile(done.LogPath)
	if strings.Count(string(log), "takt: "+note) != 1 || !strings.Contains(string(log), "second run") {
		t.Fatalf("log:\n%s", log)
	}
	events, _ := c.store.ListEvents(100)
	if !slices.ContainsFunc(events, func(e model.Event) bool {
		return e.Machine == sleeper && strings.Contains(e.Text, "went to sleep")
	}) {
		t.Fatalf("no event says %s went to sleep: %+v", sleeper, events)
	}
	c.setAsleep(sleeper, false, time.Now())
	if m, _, _ := c.store.GetMachine(sleeper); m.Asleep() {
		t.Fatalf("%s after it woke: %+v", sleeper, m)
	}
}
