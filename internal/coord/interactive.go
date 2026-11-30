package coord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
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
	if !ok {
		return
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

// applyInteractiveOn applies Interactive mode on m: in this process for the
// coordinator's own machine, over the link for a joined one.
func (c *Coordinator) applyInteractiveOn(ctx context.Context, m model.Machine, on bool) error {
	if m.SSHHost == "local" {
		if !c.ownsThisMachine() {
			return nil
		}
		for _, l := range worker.ApplyInteractive(on) {
			fmt.Fprintf(os.Stderr, "takt: %s Interactive mode: %s\n", m.Name, l)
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
	code, err := c.hub.Exec(ctx, m.Name, []string{"interactive", state}, nil, &stdout, &stderr)
	if err != nil {
		return err // a worker older than live Interactive mode refuses the command
	}
	if code != 0 {
		return fmt.Errorf("takt worker interactive %s exited %d: %s", state, code, strings.TrimSpace(stderr.String()))
	}
	for _, l := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if l != "" {
			fmt.Fprintf(os.Stderr, "takt: %s Interactive mode: %s\n", m.Name, l)
		}
	}
	return nil
}

// ownsThisMachine says whether this coordinator is the one this machine
// runs, keeping its state where Takt's does (TAKT_STATE_DIR or the OS's
// default). Another one here, a test's, has a state dir of its own, and
// must leave the host's shared slices and running jobs alone.
func (c *Coordinator) ownsThisMachine() bool {
	return filepath.Clean(c.stateDir) == filepath.Clean(DefaultStateDir())
}

// applyLocalInteractive applies the Interactive mode of the
// coordinator's own machine when the coordinator starts (its slice
// weights are gone after a reboot); joined machines get theirs as they
// connect.
func (c *Coordinator) applyLocalInteractive() {
	ms, err := c.store.ListMachines()
	if err != nil {
		return
	}
	for _, m := range ms {
		if m.SSHHost == "local" {
			c.applyInteractive(m.Name)
		}
	}
}
