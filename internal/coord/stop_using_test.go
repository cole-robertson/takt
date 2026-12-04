//go:build unix

// These run jobs through a shell and check their processes end, as on
// the Linux and macOS machines Takt runs jobs on.

package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
	"takt.now/takt/internal/worker"
)

// stopsOnWorker records the jobs Takt stopped on a machine, then stops them
// for real on this machine, as worker.Stop does for the coordinator's own.
type stopsOnWorker struct {
	mu   sync.Mutex
	seen []string
}

func (s *stopsOnWorker) stop(m model.Machine, jobID string) {
	s.mu.Lock()
	s.seen = append(s.seen, m.Name+":"+jobID)
	s.mu.Unlock()
	_ = worker.Stop(jobID)
}

func (s *stopsOnWorker) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

// twoRunsCommand sleeps on its first run (writing its pid) and ends at once
// on its second, so a test can tell the runs apart.
func twoRunsCommand(dir string) string {
	mark, pid := filepath.Join(dir, "first-run"), filepath.Join(dir, "pid")
	return fmt.Sprintf(`if [ -f %[1]s ]; then echo second run; else touch %[1]s; echo first run; sleep 120 & echo $! > %[2]s; wait; fi`, mark, pid)
}

func processGone(t *testing.T, pidFile string) bool {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the first run wrote no pid: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if pid <= 0 {
		t.Fatalf("pid file holds %q", raw)
	}
	err = syscall.Kill(pid, 0)
	return err == syscall.ESRCH
}

func TestStoppingAMachineSendsItsRunningJobToAnotherOne(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stops := &stopsOnWorker{}
	c.stopFn = stops.stop
	c.probeFn = idleProbe // placement mustn't hang on how busy this machine is
	// Two machines whose workers run their jobs here.
	for _, name := range []string{"worker-a", "worker-b"} {
		linkWorker(t, c, name, false)
	}
	c.StartLoops()

	dir := t.TempDir()
	j, err := c.Submit(model.Job{Command: twoRunsCommand(dir), Kind: "two runs", Detached: true,
		Priority: model.PriorityExplore, GroupID: "g1", Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	var first model.Job
	waitFor(t, "the first run to start", 30*time.Second, func() bool {
		first, _, _ = c.store.GetJob(j.ID)
		log, _ := os.ReadFile(first.LogPath) // streamed over the link
		return first.State == model.StateRunning && strings.Contains(string(log), "first run")
	})
	stopped := first.Machine

	res, err := c.StopUsing(stopped, true)
	if err != nil || res.Requeued != 1 || !res.Machine.Paused() {
		t.Fatalf("stop using %s: %+v %v", stopped, res, err)
	}
	// At once: back in the queue, a new attempt, no retry or failure counted.
	now, _, _ := c.store.GetJob(j.ID)
	if now.State != model.StateQueued || now.Machine != "" || now.Retries != 0 || now.Requeues != 1 || now.WasteCause != "" {
		t.Fatalf("right after the stop: %+v", now)
	}
	if now.Priority != model.PriorityExplore || now.GroupID != "g1" || now.Needs.Cores != 1 || now.Needs.MemMB != 256 || now.DedupeKey != first.DedupeKey {
		t.Fatalf("the job lost its priority, group, sizing or dedupe key: %+v", now)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Machine == stopped || done.Retries != 0 || done.Requeues != 1 {
		t.Fatalf("after the stop the job should run again on another machine: %+v", done)
	}
	if got := stops.list(); len(got) != 1 || got[0] != stopped+":"+j.ID {
		t.Fatalf("stopped on the worker: %q, want %s:%s", got, stopped, j.ID)
	}
	waitFor(t, "the first run's process to end", 10*time.Second, func() bool { return processGone(t, filepath.Join(dir, "pid")) })
	log, _ := os.ReadFile(done.LogPath)
	want := "takt: " + machineLabelFor(res.Machine) + " was stopped, so this job went back to the queue"
	if strings.Count(string(log), want) != 1 || !strings.Contains(string(log), "first run") || !strings.Contains(string(log), "second run") ||
		strings.Index(string(log), want) > strings.Index(string(log), "second run") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestAHereJobWaitsForItsStoppedMachineAndRunsWhenUsedAgain(t *testing.T) {
	hostJobs(t)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stops := &stopsOnWorker{}
	c.stopFn = stops.stop
	// Under load the real probe of this machine reported its CPU busy and
	// its memory taken, and the job waited past the test's timeouts for
	// room: the workers report an idle machine of a fixed size instead.
	c.probeFn = idleProbe
	// Another machine with room, which a --here job must never use.
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, OS: "linux", Cores: 12, MemTotalMB: 32000, MemAvailMB: 30000, Features: []string{"linux"}})
	linkWorker(t, c, "workstation", true)
	c.StartLoops()

	dir := t.TempDir()
	j, err := c.Submit(model.Job{Command: twoRunsCommand(dir), Kind: "here", Detached: true, Here: true,
		Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the --here job to start", 30*time.Second, func() bool {
		cur, _, _ := c.store.GetJob(j.ID)
		_, err := os.Stat(filepath.Join(dir, "pid"))
		return cur.State == model.StateRunning && cur.Machine == "workstation" && err == nil
	})
	res, err := c.StopUsing("workstation", true)
	if err != nil || res.Requeued != 1 {
		t.Fatalf("stop using workstation: %+v %v", res, err)
	}
	reason := func() string {
		st, _ := c.Status()
		for _, q := range st.Queued {
			if q.ID == j.ID {
				return q.WaitReason
			}
		}
		return ""
	}
	// Until the stop on workstation ends it says "going back to the queue:
	// Takt is stopping it on workstation", and Status shows the reasons of
	// the last tick, so right after StopUsing it can still show the one
	// from before the stop: the wait reason is checked once the stop has
	// ended, not on the first poll that happens to match.
	waitFor(t, "the stop on workstation to end", 20*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, stopping := c.requeueing[j.ID]
		return !stopping
	})
	want := "waits for workstation to run jobs again (its Run jobs here is off; takt machine set workstation --jobs on turns it on)"
	waitFor(t, "the wait reason "+want, 20*time.Second, func() bool { return reason() == want })
	waitFor(t, "the first run's process to end", 10*time.Second, func() bool { return processGone(t, filepath.Join(dir, "pid")) })
	time.Sleep(500 * time.Millisecond) // several ticks: it still waits, and never on gpubox
	if cur, _, _ := c.store.GetJob(j.ID); cur.State != model.StateQueued || reason() != want {
		t.Fatalf("while workstation is stopped: %+v, %q", cur, reason())
	}

	if _, err := c.StopUsing("workstation", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done, err := c.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != model.StateDone || done.Machine != "workstation" || done.Retries != 0 || done.Requeues != 1 {
		t.Fatalf("after use again: %+v", done)
	}
}

// After its owner installed the polkit rule on gpubox, Takt kept saying it
// can't suspend: check again reads gpubox's power settings at once.
func TestCheckAgainReadsAMachinesPowerSettingsNow(t *testing.T) {
	c, cfg := remoteFleet(t)
	fixed := false
	var mu sync.Mutex
	c.probeFn = func(_ context.Context, m model.Machine) (model.Machine, error) {
		if m.Name != "gpubox" {
			return m, errors.New("unreachable")
		}
		mu.Lock()
		defer mu.Unlock()
		m.Power = &power.Info{Wakeable: true, MAC: "30:c5:99:a8:ed:44", CanSuspend: fixed}
		if !fixed {
			m.Power.SuspendFix = power.PolkitSuspendRule("dev")
		}
		return m, nil
	}
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Online: true, Cores: 12,
		Power: &power.Info{Wakeable: true, MAC: "30:c5:99:a8:ed:44", SuspendFix: power.PolkitSuspendRule("dev")}})
	_ = c.store.UpsertMachine(model.Machine{Name: "homeserver", Online: false, Cores: 4})

	ms, err := c.CheckAgain("gpubox")
	if err != nil || ms.SleepWhyNot == "" || ms.Power.CanSuspend {
		t.Fatalf("before the fix: %+v %v", ms, err)
	}
	mu.Lock()
	fixed = true // the polkit rule went in
	mu.Unlock()

	// From this machine's dashboard, with its header.
	srv := httptest.NewServer(c.WebHandler())
	defer srv.Close()
	post := func(body string, header bool) (int, model.MachineStatus) {
		req, _ := http.NewRequest("POST", srv.URL+"/api/check-again", strings.NewReader(body))
		if header {
			req.Header.Set("X-Takt", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out model.MachineStatus
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, _ := post(`{"machine":"gpubox"}`, false); code != http.StatusForbidden {
		t.Fatalf("check again without the X-Takt header: %d", code)
	}
	code, out := post(`{"machine":"gpubox"}`, true)
	if code != 200 || out.SleepWhyNot != "" || out.Power == nil || !out.Power.CanSuspend || out.Name != "gpubox" {
		t.Fatalf("check again after the fix: %d %+v", code, out)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); !m.Power.Ready() {
		t.Fatalf("the fresh reading wasn't kept: %+v", m.Power)
	}
	if code, _ := post(`{"machine":"homeserver"}`, true); code != http.StatusConflict {
		t.Fatalf("check again on an offline machine: %d", code)
	}

	// Over HTTPS gpubox checks itself, never another machine.
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if ms, err := cl.CheckAgain(ctx, "gpubox"); err != nil || ms.SleepWhyNot != "" {
		t.Fatalf("gpubox checking itself: %+v %v", ms, err)
	}
	if _, err := cl.CheckAgain(ctx, "homeserver"); err == nil || !strings.Contains(err.Error(), "only its own") {
		t.Fatalf("gpubox checking homeserver: %v", err)
	}
}
