package coord

import (
	"errors"
	"strings"

	"takt.now/takt/internal/model"
)

// ErrPinnedToMachine refuses a job that names a machine instead of what it
// needs: agents that could pin always did, and the other machines idled.
var ErrPinnedToMachine = errors.New("Takt places jobs by what they need; ask for a capability like darwin or cuda instead of a machine (or --here for this machine's running services)")

// placeByNeeds turns a submission into needs Takt can place: it refuses
// machine pins, makes --here (and its old spelling, the local feature) run on
// the submitting machine, and turns an operator pin (Takt's own canary) into
// the internal machine pin.
func placeByNeeds(j *model.Job) error {
	var feats []string
	// The old plain gpu means cuda (the client said so on stderr).
	canon, _ := model.CanonicalFeatures(j.Needs.Features)
	for _, f := range canon {
		switch {
		case strings.HasPrefix(f, "on:"):
			return ErrPinnedToMachine
		case f == "local":
			j.Here = true
		default:
			feats = append(feats, f)
		}
	}
	if j.Here {
		if j.Submitter != "" {
			// Submitted from another joined machine over HTTPS: it runs
			// there, on that machine's own worker, in its checkout.
			feats = append(feats, "on:"+j.Submitter)
		} else {
			// Submitted over the coordinator's own socket: "local" is that
			// machine's feature.
			feats = append(feats, "local")
		}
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
		case f == "local":
			parts = append(parts, "runs here")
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
