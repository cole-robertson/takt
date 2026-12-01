package coord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"takt.now/takt/internal/model"
)

// SetInteractive turns a machine's Interactive mode on or off and logs who
// asked ("the dashboard", "the CLI or MCP"), as SetAutoSleep does. In
// Interactive mode someone uses the machine: Takt leaves 2 of its cores (1 on a
// machine with 4 or fewer) and 4 GB unbooked for them, and runs jobs there at the
// lowest CPU and IO priority. The scheduler books the new headroom from its
// next tick, and the machine's worker applies the new priority at once, to
// the jobs already running there too.
func (c *Coordinator) SetInteractive(name string, on bool, from string) error {
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no machine named %q", name)
	}
	if m.InteractiveMode() != on || m.Interactive == nil {
		state := "off"
		if on {
			state = "on"
		}
		if from == "" {
			from = "an API call"
		}
		fmt.Fprintf(os.Stderr, "takt: Interactive mode %s for %s, from %s\n", state, name, from)
	}
	m.Interactive = &on
	if err := c.store.UpsertMachine(m); err != nil {
		return err
	}
	c.triggerTick()
	c.applyInteractive(name)
	return nil
}

// InteractiveApplyTimeout bounds how long the coordinator waits for a worker to
// apply Interactive mode.
var InteractiveApplyTimeout = 20 * time.Second

// applyInteractive tells name's worker its Interactive mode, so it lowers or raises
// the slices its jobs run in right away, and records what it applied. A
// machine that isn't connected gets it when it connects again; until then
// its worker keeps the mode it last applied, and jobs it starts take the
// mode they were sent with.
func (c *Coordinator) applyInteractive(name string) {
	m, ok, _ := c.store.GetMachine(name)
	if !ok || m.EphemeralJob != "" {
		return // a Windows job's own VM has no settings
	}
	on := m.InteractiveMode()
	ctx, cancel := context.WithTimeout(context.Background(), InteractiveApplyTimeout)
	defer cancel()
	fn := c.interactiveFn
	if fn == nil {
		fn = c.applyInteractiveOn
	}
	if err := fn(ctx, m, on); err != nil {
		if !errors.Is(err, errNotConnected) {
			fmt.Fprintf(os.Stderr, "takt: %s Interactive mode: %v\n", name, err)
		}
		return
	}
	// Read it again: a probe or another setting may have changed it meanwhile.
	cur, ok, _ := c.store.GetMachine(name)
	if !ok || cur.InteractiveMode() != on {
		return // changed again; that change applies its own
	}
	if cur.InteractiveApplied != nil && *cur.InteractiveApplied == on {
		return
	}
	cur.InteractiveApplied = &on
	_ = c.store.UpsertMachine(cur)
}

var errNotConnected = errors.New("not connected")

// applyInteractiveOn applies Interactive mode on m, over its link.
func (c *Coordinator) applyInteractiveOn(ctx context.Context, m model.Machine, on bool) error {
	if c.hub == nil || !c.hub.Connected(m.Name) {
		return errNotConnected
	}
	state := "off"
	if on {
		state = "on"
	}
	var applied []string
	if err := c.hub.Call(ctx, m.Name, []string{"interactive", state}, nil, nil, &applied); err != nil {
		return err
	}
	for _, l := range applied {
		fmt.Fprintf(os.Stderr, "takt: %s Interactive mode: %s\n", m.Name, l)
	}
	return nil
}
