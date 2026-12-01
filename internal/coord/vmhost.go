package coord

import "takt.now/takt/internal/model"

// Every VM job (a macOS VM on a Mac, a container in a Mac's Linux VM, a
// Windows VM on a KVM host) belongs to the physical machine that runs it:
// it is placed on, reserved against, recorded under and shown with that
// machine, tagged with its VM kind (sched.VMKind). A VM never appears as a
// machine of its own. Only a Windows job's VM has a worker of its own,
// which the coordinator talks to over the link: hostOf maps it back.

// hostOf is the physical machine behind m: m itself, or for a Windows
// job's own VM worker, the machine that runs that VM.
func (c *Coordinator) hostOf(m model.Machine) model.Machine {
	host := c.tokens.vmHost(m.Name)
	if host == "" {
		return m
	}
	if h, ok, _ := c.store.GetMachine(host); ok {
		return h
	}
	return model.Machine{Name: host}
}

// hostName is hostOf for a machine known by name.
func (c *Coordinator) hostName(name string) string {
	if host := c.tokens.vmHost(name); host != "" {
		return host
	}
	return name
}
