package coord

import (
	"errors"
	"fmt"
	"strings"

	"takt.now/takt/internal/model"
)

// ErrPinnedToMachine refuses a job that names a machine instead of what it
// needs: agents that could pin always did, and the other machines idled.
var ErrPinnedToMachine = errors.New("Takt places jobs by what they need; ask for a capability like darwin or cuda instead of a machine (or --here for this machine's running services, or --machine <name> to test one machine)")

// ErrNoWorkerHere refuses a --here job on a coordinator whose own machine
// runs no worker to run it.
var ErrNoWorkerHere = errors.New("this machine runs no Takt worker to run --here jobs; run takt setup")

// placeByNeeds turns a submission into needs Takt can place: it refuses
// machine pins as features, makes --here run on the submitting machine
// (self, when it came over the coordinator's own socket), and turns
// --machine (testing one machine, Takt's own canary) into the internal
// machine pin.
func placeByNeeds(j *model.Job, self string) error {
	var feats []string
	// The old plain gpu means cuda (the client said so on stderr).
	canon, _ := model.CanonicalFeatures(j.Needs.Features)
	for _, f := range canon {
		if strings.HasPrefix(f, "on:") {
			return ErrPinnedToMachine
		}
		feats = append(feats, f)
	}
	if j.Here {
		on := j.Submitter // another joined machine, over HTTPS
		if on == "" {
			on = self
		}
		if on == "" {
			return ErrNoWorkerHere
		}
		// A job that runs here (--here, or a checkout Takt can't ship: no
		// git, no image) can go nowhere else; naming this machine is fine.
		if j.PinMachine != "" && j.PinMachine != on {
			return fmt.Errorf("this job runs here on %s, in this checkout as it is (--here, or it has no image to run in elsewhere), so it can't go to %s: leave --machine out, or give the project a .devcontainer", on, j.PinMachine)
		}
		j.PinMachine = ""
		feats = append(feats, "on:"+on)
	}
	if j.PinMachine != "" {
		feats = append(feats, "on:"+j.PinMachine)
	}
	j.Needs.Features = feats
	return nil
}

// describeNeeds words a job's needs for its wait reason: --here and
// --machine read as what they are, not as features.
func describeNeeds(features []string, here bool) string {
	var parts []string
	for _, f := range features {
		switch {
		case here && strings.HasPrefix(f, "on:"):
			parts = append(parts, "runs here on "+strings.TrimPrefix(f, "on:"))
		case strings.HasPrefix(f, "on:"):
			parts = append(parts, "sent to "+strings.TrimPrefix(f, "on:")+" with --machine")
		default:
			parts = append(parts, "needs "+f)
		}
	}
	return strings.Join(parts, ", ")
}

// refusePin says why a job sent to one machine by name (takt run
// --machine) can't go there: no such machine, or one that is not used
// (Run jobs here off), which takes a job by name only from the
// coordinator's machine, where whoever tests it sits.
func refusePin(machines []model.Machine, j model.Job) error {
	if j.PinMachine == "" {
		return nil
	}
	for _, m := range machines {
		if !m.HasFeature("on:" + j.PinMachine) {
			continue
		}
		if m.EphemeralJob != "" {
			return fmt.Errorf("%s is a Windows job's own VM, which runs only that job; ask for --feature windows instead", m.Name)
		}
		if m.Paused() && j.Submitter != "" {
			return fmt.Errorf("%s has jobs off (Run jobs here is off), so it takes a job sent to it with --machine only from the coordinator's machine: run this there, or turn Run jobs here on first (takt machine set %s --jobs on)", m.Name, m.Name)
		}
		return nil
	}
	return fmt.Errorf("no machine named %q; takt status lists them", j.PinMachine)
}
