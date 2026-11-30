package coord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// SetDesktopFrom turns a machine's Desktop mode on or off and logs who
// asked ("the dashboard", "the CLI or MCP"), as SetAutoSleepFrom does. In
// Desktop mode someone uses the machine: Takt leaves 2 of its cores (1 on a
// machine with 4 or fewer) and 4 GB unbooked for them, and runs jobs there at the
// lowest CPU and IO priority. The scheduler books the new headroom from its
// next tick, and the machine's worker applies the new priority at once, to
// the jobs already running there too.
func (c *Coordinator) SetDesktopFrom(name string, on bool, from string) error {
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no machine named %q", name)
	}
	if m.DesktopMode() != on || m.Desktop == nil {
		state := "off"
		if on {
			state = "on"
		}
		if from == "" {
			from = "an API call"
		}
		fmt.Fprintf(os.Stderr, "takt: Desktop mode %s for %s, from %s\n", state, name, from)
	}
	m.Desktop = &on
	if err := c.store.UpsertMachine(m); err != nil {
		return err
	}
	c.triggerTick()
	c.applyDesktop(name)
	return nil
}

// DesktopApplyTimeout bounds how long the coordinator waits for a worker to
// apply Desktop mode.
var DesktopApplyTimeout = 20 * time.Second

// applyDesktop tells name's worker its Desktop mode, so it lowers or raises
// the slices its jobs run in right away, and records what it applied. A
// machine that isn't connected gets it when it connects again; until then
// its worker keeps the mode it last applied, and jobs it starts take the
// mode they were sent with.
func (c *Coordinator) applyDesktop(name string) {
	m, ok, _ := c.store.GetMachine(name)
	if !ok {
		return
	}
	on := m.DesktopMode()
	ctx, cancel := context.WithTimeout(context.Background(), DesktopApplyTimeout)
	defer cancel()
	fn := c.desktopFn
	if fn == nil {
		fn = c.applyDesktopOn
	}
	if err := fn(ctx, m, on); err != nil {
		if !errors.Is(err, errNotConnected) {
			fmt.Fprintf(os.Stderr, "takt: %s Desktop mode: %v\n", name, err)
		}
		return
	}
	// Read it again: a probe or another setting may have changed it meanwhile.
	cur, ok, _ := c.store.GetMachine(name)
	if !ok || cur.DesktopMode() != on {
		return // changed again; that change applies its own
	}
	if cur.DesktopApplied != nil && *cur.DesktopApplied == on {
		return
	}
	cur.DesktopApplied = &on
	_ = c.store.UpsertMachine(cur)
}

var errNotConnected = errors.New("not connected")

// applyDesktopOn applies Desktop mode on m: in this process for the
// coordinator's own machine, over the link for a joined one.
func (c *Coordinator) applyDesktopOn(ctx context.Context, m model.Machine, on bool) error {
	if m.SSHHost == "local" {
		for _, l := range worker.ApplyDesktop(on) {
			fmt.Fprintf(os.Stderr, "takt: %s Desktop mode: %s\n", m.Name, l)
		}
		return nil
	}
	if c.hub == nil || !c.hub.Connected(m.Name) {
		return errNotConnected
	}
	state := "off"
	if on {
		state = "on"
	}
	var stdout, stderr strings.Builder
	code, err := c.hub.Exec(ctx, m.Name, []string{"desktop", state}, nil, &stdout, &stderr)
	if err != nil {
		return err // a worker older than live Desktop mode refuses the command
	}
	if code != 0 {
		return fmt.Errorf("takt worker desktop %s exited %d: %s", state, code, strings.TrimSpace(stderr.String()))
	}
	for _, l := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if l != "" {
			fmt.Fprintf(os.Stderr, "takt: %s Desktop mode: %s\n", m.Name, l)
		}
	}
	return nil
}

// applyLocalDesktop applies the Desktop mode of the
// coordinator's own machine when the coordinator starts (its slice
// weights are gone after a reboot); joined machines get theirs as they
// connect.
func (c *Coordinator) applyLocalDesktop() {
	ms, err := c.store.ListMachines()
	if err != nil {
		return
	}
	for _, m := range ms {
		if m.SSHHost == "local" {
			c.applyDesktop(m.Name)
		}
	}
}
