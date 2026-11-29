package coord

import (
	"errors"
	"slices"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

func TestJobsAskForNeedsNotMachines(t *testing.T) {
	j := model.Job{Needs: model.Needs{Features: []string{"on:flow"}}}
	if err := placeByNeeds(&j); !errors.Is(err, ErrPinnedToMachine) {
		t.Fatalf("a machine pin got through: %v", err)
	}

	// --here, and its old spelling, run on the submitting machine.
	for _, j := range []model.Job{{Here: true}, {Needs: model.Needs{Features: []string{"local", "gpu"}}}} {
		if err := placeByNeeds(&j); err != nil {
			t.Fatal(err)
		}
		if !j.Here || !slices.Contains(j.Needs.Features, "local") {
			t.Fatalf("not a here-job: %+v", j)
		}
	}

	// Takt's own canary pins on purpose.
	op := model.Job{PinMachine: "flow", Needs: model.Needs{Features: []string{"gpu"}}}
	if err := placeByNeeds(&op); err != nil || !slices.Equal(op.Needs.Features, []string{"gpu", "on:flow"}) {
		t.Fatalf("operator pin: %v %v", err, op.Needs.Features)
	}
	if got := describeNeeds([]string{"local"}); got != "runs here" {
		t.Fatalf("%q", got)
	}
}

func TestHereJobsRunOnlyOnTheSubmittingMachine(t *testing.T) {
	now := time.Now()
	local := model.Machine{Name: "local", SSHHost: "local", OS: "linux", Cores: 24, MemTotalMB: 60000, MemAvailMB: 40000, Online: true, Features: []string{"linux", "local"}}
	flow := model.Machine{Name: "flow", Link: true, OS: "linux", Cores: 12, MemTotalMB: 31000, MemAvailMB: 25000, Online: true, Features: []string{"linux", "gpu"}}
	j := model.Job{Here: true, WorkDir: "/home/carmine/Work/app", Needs: model.Needs{Cores: 2, MemMB: 2048}}
	if err := placeByNeeds(&j); err != nil {
		t.Fatal(err)
	}
	if sched.MachineFitsStatic(flow, j, j.Needs, now) {
		t.Fatal("a here-job was moved to another machine")
	}
	if !sched.MachineFitsStatic(local, j, j.Needs, now) {
		t.Fatal("a here-job didn't fit the machine it was submitted on")
	}
}
