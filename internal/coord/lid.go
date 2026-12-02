package coord

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// Closing a laptop's lid always wins over Takt's jobs. A Windows worker
// lets its machine sleep as its lid action says, and reports the lid
// (POST /worker/lid, then in every probe): the machine shows asleep (lid
// closed), the jobs running there go straight back to the queue, as when
// someone stops using a machine (no failure or retry counted), and it
// takes none until its lid opens. Takt never wakes it meanwhile.

// LidStopWait is how long a job from a machine whose lid closed waits for
// its run there to stop before it may start elsewhere: a machine on its
// way to sleep may never answer, and the reaper stops the run once it
// connects again.
var LidStopWait = 10 * time.Second

// workerLid records what a worker said of its lid.
func (c *Coordinator) workerLid(w http.ResponseWriter, r *http.Request) {
	name := c.tokens.machineFor(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if name == "" {
		http.Error(w, "unknown machine", http.StatusUnauthorized)
		return
	}
	var rep worker.LidReport
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		http.Error(w, "a lid report needs {\"closed\": true|false}", http.StatusBadRequest)
		return
	}
	c.setLid(name, rep.Closed, time.Now())
	w.WriteHeader(http.StatusNoContent)
}

// setLid records that name's lid closed or opened, and acts on a change.
func (c *Coordinator) setLid(name string, closed bool, now time.Time) {
	c.mu.Lock()
	if c.lidReportAt == nil {
		c.lidReportAt = map[string]time.Time{}
	}
	c.lidReportAt[name] = now
	m, ok, _ := c.store.GetMachine(name)
	if !ok {
		c.mu.Unlock()
		return
	}
	changed := applyLid(&m, closed, now)
	if changed || closed {
		_ = c.store.UpsertMachine(m)
	}
	c.mu.Unlock()
	if changed {
		c.lidChanged(m)
	}
}

// lidReportedSince says whether name's worker reported its lid at or
// after t.
func (c *Coordinator) lidReportedSince(name string, t time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.lidReportAt[name]
	return ok && !at.Before(t)
}

// applyLid sets m's lid and says whether it changed: closed, m is asleep
// from now (unless it already was); opened, it is awake again.
func applyLid(m *model.Machine, closed bool, now time.Time) bool {
	changed := m.LidClosed != closed
	m.LidClosed = closed
	switch {
	case closed && !m.Asleep():
		m.AsleepSince = now
	case !closed && changed:
		m.AsleepSince = time.Time{}
	}
	return changed
}

// lidChanged acts on m's lid having just closed or opened: closed, the
// jobs running there go back to the queue.
func (c *Coordinator) lidChanged(m model.Machine) {
	if !m.LidClosed {
		fmt.Fprintf(os.Stderr, "takt: %s's lid was opened; it takes jobs again\n", m.Name)
		c.triggerTick()
		return
	}
	n := c.requeueFrom(m, m.Name+"'s lid was closed; back to the queue", LidStopWait)
	fmt.Fprintf(os.Stderr, "takt: %s's lid was closed; it is asleep and takes no jobs until it opens (%d running job(s) went back to the queue)\n", m.Name, n)
	if n > 0 {
		jobs := "its running job went"
		if n > 1 {
			jobs = fmt.Sprintf("its %d running jobs went", n)
		}
		_, _ = c.addEvent(m.Name, WorkerEvent{Kind: "sleep", Text: fmt.Sprintf("%s's lid was closed, so %s back to the queue; it takes jobs again once its lid opens", m.Name, jobs)})
	}
	c.triggerTick()
}
