package coord

import (
	"fmt"
	"os"
	"strings"
	"time"

	"takt.now/takt/internal/model"
)

// A paused machine stays joined and keeps reporting its stats, but Takt
// starts no new jobs there and neither puts it to sleep nor wakes it. The
// jobs it already runs finish. It is for a machine someone wants to
// themselves for a while: a laptop on the move, a Mac in use for a demo.

// resolveMachine finds a machine by its name in Takt, or the coordinator's
// own machine ("local") by its hostname, so takt pause chalk works there.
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

// SetPaused pauses or resumes a machine and returns it as it now is.
// Pausing a paused machine keeps the time it was first paused.
func (c *Coordinator) SetPaused(name string, on bool) (model.Machine, error) {
	m, err := c.resolveMachine(name)
	if err != nil {
		return model.Machine{}, err
	}
	switch {
	case on && !m.Paused():
		m.PausedSince = time.Now()
		fmt.Fprintf(os.Stderr, "takt: paused %s\n", m.Name)
	case !on && m.Paused():
		m.PausedSince = time.Time{}
		fmt.Fprintf(os.Stderr, "takt: resumed %s\n", m.Name)
	default:
		return m, nil
	}
	if err := c.store.UpsertMachine(m); err != nil {
		return model.Machine{}, err
	}
	c.triggerTick()
	return m, nil
}

// keepCoordinatorFields copies onto a freshly probed machine record what
// the coordinator decides and a probe can't know: whether Takt put it to
// sleep, its auto-sleep setting and whether someone paused it.
func keepCoordinatorFields(updated *model.Machine, cur model.Machine) {
	updated.AsleepSince, updated.AutoSleep, updated.PausedSince = cur.AsleepSince, cur.AutoSleep, cur.PausedSince
}

// PauseResult is what pause and resume answer: the machine, and how many
// jobs it still runs (they finish).
type PauseResult struct {
	Machine model.Machine `json:"machine"`
	Running int           `json:"running"`
}
