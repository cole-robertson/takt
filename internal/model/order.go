package model

import "sort"

// MachineGroup is where a machine in state sits in a list of machines, top
// to bottom: the ones that take jobs (working or ready), the ones that will
// soon (getting ready, needing setup), asleep ones Takt wakes for work, the
// ones nobody wants used, and last the ones out of reach (offline or waiting
// for a login). A machine moves in the list only when it changes group.
func MachineGroup(state string) int {
	switch state {
	case StateReady:
		return 0
	case StateGettingReady, StateNeedsSetup:
		return 1
	case StateAsleep:
		return 2
	case StateMachineStopped:
		return 3
	}
	return 4
}

// IsLocal says whether m is the coordinator's own machine.
func (m Machine) IsLocal() bool { return m.SSHHost == "local" || m.Name == "local" }

// SortMachines puts machines in the order takt status, takt machines and
// the dashboard list them: by group, then in order, the order someone set
// by dragging them on the dashboard. Machines order doesn't name come after
// the ones it does, the coordinator's own machine first, then by name.
func SortMachines[T any](ms []T, machine func(T) Machine, order []string) {
	pos := make(map[string]int, len(order))
	for i, n := range order {
		if _, dup := pos[n]; !dup {
			pos[n] = i
		}
	}
	type key struct {
		group, pos int
		local      bool
		name       string
	}
	keyOf := func(t T) key {
		m := machine(t)
		state := m.State
		if state == "" {
			state = m.MachineState()
		}
		p, placed := pos[m.Name]
		if !placed {
			p = len(order)
		}
		return key{MachineGroup(state), p, m.IsLocal(), m.Name}
	}
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := keyOf(ms[i]), keyOf(ms[j])
		if a.group != b.group {
			return a.group < b.group
		}
		if a.pos != b.pos {
			return a.pos < b.pos
		}
		if a.local != b.local {
			return a.local
		}
		return a.name < b.name
	})
}
