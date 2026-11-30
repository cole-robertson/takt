package coord

import (
	"fmt"
	"os"
)

// SetDesktopFrom turns a machine's Desktop mode on or off and logs who
// asked ("the dashboard", "the CLI or MCP"), as SetAutoSleepFrom does. In
// Desktop mode someone uses the machine: Takt leaves 2 of its cores (1 on a
// machine with 4 or fewer) and 4 GB unbooked for them, and runs jobs there at the
// lowest CPU and IO priority. Jobs already running keep their priority; the
// next ones placed there get the new one.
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
	return nil
}
