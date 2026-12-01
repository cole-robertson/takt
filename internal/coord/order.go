package coord

import (
	"fmt"

	"takt.now/takt/internal/model"
)

// machineOrder is the order someone dragged the machines into on the
// dashboard, without machines that are gone (removed, or a job's own VM).
func (c *Coordinator) machineOrder(machines []model.Machine) []string {
	stored, _ := c.store.MachineOrder()
	known := fleetNames(machines)
	out := make([]string, 0, len(stored))
	for _, n := range stored {
		if known[n] {
			out = append(out, n)
		}
	}
	return out
}

func fleetNames(machines []model.Machine) map[string]bool {
	known := make(map[string]bool, len(machines))
	for _, m := range machines {
		if m.EphemeralJob == "" {
			known[m.Name] = true
		}
	}
	return known
}

// SetMachineOrder keeps the order the dashboard's drag left the machines
// in, so every browser and takt status list them alike. Names it doesn't
// know are left out, and a name given twice counts where it first appears.
func (c *Coordinator) SetMachineOrder(names []string) ([]string, error) {
	machines, err := c.store.ListMachines()
	if err != nil {
		return nil, err
	}
	known := fleetNames(machines)
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, n := range names {
		if known[n] && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	if len(out) == 0 && len(names) > 0 {
		return nil, fmt.Errorf("none of these machines is in the fleet")
	}
	if err := c.store.SetMachineOrder(out); err != nil {
		return nil, err
	}
	return out, nil
}
