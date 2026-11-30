package coord

import (
	"errors"
	"strings"

	"takt.now/takt/internal/model"
)

// ErrPinnedToMachine refuses a job that names a machine instead of what it
// needs: agents that could pin always did, and the other machines idled.
var ErrPinnedToMachine = errors.New("Takt places jobs by what they need; ask for a capability like darwin or cuda instead of a machine (or --here for this machine's running services)")

// ErrNoWorkerHere refuses a --here job on a coordinator whose own machine
// runs no worker to run it.
var ErrNoWorkerHere = errors.New("this machine runs no Takt worker to run --here jobs; run takt setup")

// placeByNeeds turns a submission into needs Takt can place: it refuses
// machine pins, makes --here run on the submitting machine (self, when it
// came over the coordinator's own socket), and turns an operator pin
// (Takt's own canary) into the internal machine pin.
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
		feats = append(feats, "on:"+on)
	}
	if j.PinMachine != "" {
		feats = append(feats, "on:"+j.PinMachine)
	}
	j.Needs.Features = feats
	return nil
}

// describeNeeds words a job's needs for its wait reason: --here and an
// operator pin read as what they are, not as features.
func describeNeeds(features []string, here bool) string {
	var parts []string
	for _, f := range features {
		switch {
		case here && strings.HasPrefix(f, "on:"):
			parts = append(parts, "runs here on "+strings.TrimPrefix(f, "on:"))
		case strings.HasPrefix(f, "on:"):
			parts = append(parts, "pinned to "+strings.TrimPrefix(f, "on:")+" by the operator")
		default:
			parts = append(parts, "needs "+f)
		}
	}
	return strings.Join(parts, ", ")
}
