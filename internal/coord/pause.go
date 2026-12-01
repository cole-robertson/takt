package coord

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// Stopping a machine ("stop using", called pause before) is for a machine
// someone wants to themselves for a while: a laptop on the move, a Mac in
// use for a demo. It stays joined and keeps reporting its stats, but Takt
// runs nothing there, and neither puts it to sleep nor wakes it. The jobs it
// was running are stopped there for real and go back to the queue, as if
// just submitted, so another machine with room takes them; jobs only it can
// run wait until someone uses it again. In code and in the store the state
// is still "paused" (PausedSince), so a stop outlasts upgrades.

// resolveMachine finds a machine by its name in Takt, or the coordinator's
// own machine ("local") by its hostname, so takt stop-using <its hostname> works there.
func (c *Coordinator) resolveMachine(name string) (model.Machine, error) {
	if m, ok, err := c.store.GetMachine(name); err != nil || ok {
		return m, err
	}
	all, err := c.store.ListMachines()
	if err != nil {
		return model.Machine{}, err
	}
	for _, m := range all {
		if (m.Name == "local" || m.SSHHost == "local") && m.Hostname != "" &&
			(strings.EqualFold(m.Hostname, name) || strings.EqualFold(strings.SplitN(m.Hostname, ".", 2)[0], name)) {
			return m, nil
		}
	}
	return model.Machine{}, fmt.Errorf("no machine named %q", name)
}

// SetPaused stops using a machine (on) or uses it again, and returns it as
// it now is.
func (c *Coordinator) SetPaused(name string, on bool) (model.Machine, error) {
	res, err := c.StopUsing(name, on)
	return res.Machine, err
}

// StopUsing stops using a machine (on), or uses it again. Stopping sends
// every job running there back to the queue; stopping a stopped machine
// keeps the time it was first stopped.
func (c *Coordinator) StopUsing(name string, on bool) (PauseResult, error) {
	m, err := c.resolveMachine(name)
	if err != nil {
		return PauseResult{}, err
	}
	switch {
	case on && !m.Paused():
		m.PausedSince = time.Now()
		fmt.Fprintf(os.Stderr, "takt: stopped using %s\n", m.Name)
	case !on && m.Paused():
		m.PausedSince = time.Time{}
		fmt.Fprintf(os.Stderr, "takt: using %s again\n", m.Name)
	default:
		return PauseResult{Machine: m}, nil
	}
	if err := c.store.UpsertMachine(m); err != nil {
		return PauseResult{}, err
	}
	res := PauseResult{Machine: m}
	if on {
		res.Requeued = c.requeueFrom(m)
	}
	c.triggerTick()
	return res, nil
}

// requeueFrom sends every job running on m back to the queue and returns
// how many it sent.
func (c *Coordinator) requeueFrom(m model.Machine) int {
	running, err := c.store.ListJobsByStates(model.StateRunning)
	if err != nil {
		return 0
	}
	n := 0
	for _, j := range running {
		if j.Machine == m.Name && j.AttachedTo == "" && c.requeue(j.ID, m) {
			n++
		}
	}
	return n
}

// RequeueStopWait bounds how long a job sent back to the queue waits for
// its last run to end before it may start again elsewhere.
var RequeueStopWait = 2 * time.Minute

// requeue puts a job running on stopped machine m back in the queue as if
// just submitted: same id, priority, sizing, group and dedupe key, and no
// failure or retry counted. It starts a new attempt, so the new run never
// shares a scope, container or worker log with the old one, and it is held
// until the old run is stopped on m and its goroutine has returned, so the
// two never write the job's log or state at once.
func (c *Coordinator) requeue(jobID string, m model.Machine) bool {
	c.mu.Lock()
	j, ok, _ := c.store.GetJob(jobID)
	if !ok || j.State != model.StateRunning || j.Machine != m.Name {
		c.mu.Unlock()
		return false
	}
	old := j
	backToQueue(&j)
	c.requeueing[j.ID] = "going back to the queue: Takt is stopping it on " + m.Name
	if err := c.store.SaveJob(j); err != nil {
		delete(c.requeueing, j.ID)
		c.mu.Unlock()
		return false
	}
	if cancel, ok := c.cancels[j.ID]; ok {
		cancel()
		delete(c.cancels, j.ID)
	}
	done := c.runDone[runKey(old)]
	c.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), RequeueStopWait)
		defer cancel()
		c.stopAttemptOn(ctx, m, old)
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				fmt.Fprintf(os.Stderr, "takt: job %s's last run on %s didn't end in %s; starting it again anyway\n", j.ID, m.Name, RequeueStopWait)
			}
		}
		if f, err := os.OpenFile(j.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = fmt.Fprintf(f, "\ntakt: %s was stopped, so this job went back to the queue\n", machineLabelFor(m))
			_ = f.Close()
		}
		_ = os.Remove(attachOffsetPath(j.LogPath))
		c.mu.Lock()
		delete(c.requeueing, j.ID)
		c.mu.Unlock()
		c.triggerTick()
	}()
	return true
}

// backToQueue makes a running job queued again as if just submitted, on a
// new attempt, with no failure or retry counted.
func backToQueue(j *model.Job) {
	j.State = model.StateQueued
	j.Machine, j.VM = "", ""
	j.Requeues++
	j.StartedAt = time.Time{}
	j.Reason = ""
	if j.AskedCores > 0 {
		j.Needs.Cores, j.AskedCores = j.AskedCores, 0
	}
	j.MemClampMB, j.ClampNote = 0, ""
	j.ReservedMemMB, j.ReservedCores = 0, 0
}

// stopAttemptOn stops a job's run on m for real (its scope, container or
// VM), as cancelling it does, and waits for the worker to answer.
func (c *Coordinator) stopAttemptOn(ctx context.Context, m model.Machine, j model.Job) {
	if c.stopFn != nil {
		c.stopFn(m, j.ID)
		return
	}
	if m.SSHHost == "local" {
		_ = worker.Stop(j.ID)
		return
	}
	if err := c.remoteFor(m).StopJob(ctx, j.ID); err != nil {
		// The reaper stops it once the worker answers: the job no longer
		// runs on m, so nothing keeps its attempt there.
		fmt.Fprintf(os.Stderr, "takt: stopping job %s on %s: %v\n", j.ID, m.Name, err)
	}
}

// machineLabelFor names a machine for people: the coordinator's own by its
// hostname, not "local".
func machineLabelFor(m model.Machine) string {
	if m.Name == "local" && m.Hostname != "" {
		return m.Hostname
	}
	return m.Name
}

func runKey(j model.Job) string { return fmt.Sprintf("%s#%d", j.ID, j.Attempt()) }

// trackRun notes that a goroutine runs this attempt of j; the function it
// returns marks it done. A second call for the same attempt (runJob, then
// attachAndFinish) leaves the first in charge.
func (c *Coordinator) trackRun(j model.Job) func() {
	key := runKey(j)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.runDone[key]; ok {
		return func() {}
	}
	ch := make(chan struct{})
	c.runDone[key] = ch
	return func() {
		c.mu.Lock()
		if c.runDone[key] == ch {
			delete(c.runDone, key)
		}
		c.mu.Unlock()
		close(ch)
	}
}

// keepCoordinatorFields copies onto a freshly probed machine record what
// the coordinator decides and a probe can't know: whether Takt put it to
// sleep, its auto-sleep, Interactive and capability settings and whether someone stopped using it.
func keepCoordinatorFields(updated *model.Machine, cur model.Machine) {
	updated.AsleepSince, updated.AutoSleep, updated.PausedSince = cur.AsleepSince, cur.AutoSleep, cur.PausedSince
	updated.Interactive, updated.InteractiveApplied = cur.Interactive, cur.InteractiveApplied
	updated.WindowsVMs, updated.MacOSVMs, updated.LinuxVM = cur.WindowsVMs, cur.MacOSVMs, cur.LinuxVM
	// A Windows job's own worker says nothing of its job in its probe: lose
	// this and it shows up as a machine of its own and gets settings.
	updated.EphemeralJob = cur.EphemeralJob
}

// PauseResult is what stop-using and use-again answer: the machine, and how
// many of its running jobs went back to the queue.
type PauseResult struct {
	Machine  model.Machine `json:"machine"`
	Requeued int           `json:"requeued"`
}
