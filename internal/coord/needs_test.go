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
	j := model.Job{Needs: model.Needs{Features: []string{"on:gpubox"}}}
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

	// Takt's own canary pins on purpose; the old plain gpu becomes cuda.
	op := model.Job{PinMachine: "gpubox", Needs: model.Needs{Features: []string{"gpu"}}}
	if err := placeByNeeds(&op); err != nil || !slices.Equal(op.Needs.Features, []string{"cuda", "on:gpubox"}) {
		t.Fatalf("operator pin: %v %v", err, op.Needs.Features)
	}
	if got := describeNeeds([]string{"local"}, true); got != "runs here" {
		t.Fatalf("%q", got)
	}
}

func TestHereJobsRunOnlyOnTheSubmittingMachine(t *testing.T) {
	now := time.Now()
	local := model.Machine{Name: "local", SSHHost: "local", OS: "linux", Cores: 24, MemTotalMB: 60000, MemAvailMB: 40000, Online: true, Features: []string{"linux", "local"}}
	gpubox := model.Machine{Name: "gpubox", Link: true, OS: "linux", Cores: 12, MemTotalMB: 31000, MemAvailMB: 25000, Online: true, Features: []string{"linux", "gpu"}}
	j := model.Job{Here: true, WorkDir: "/home/dev/Work/app", Needs: model.Needs{Cores: 2, MemMB: 2048}}
	if err := placeByNeeds(&j); err != nil {
		t.Fatal(err)
	}
	if sched.MachineFitsStatic(gpubox, j, j.Needs, now) {
		t.Fatal("a here-job was moved to another machine")
	}
	if !sched.MachineFitsStatic(local, j, j.Needs, now) {
		t.Fatal("a here-job didn't fit the machine it was submitted on")
	}
}

func TestHereJobsFromAnotherMachineRunOnItsWorker(t *testing.T) {
	now := time.Now()
	local := model.Machine{Name: "local", SSHHost: "local", OS: "linux", Cores: 24, MemTotalMB: 60000, MemAvailMB: 40000, Online: true, Features: []string{"linux", "local"}}
	gpubox := model.Machine{Name: "gpubox", Link: true, OS: "linux", Cores: 12, MemTotalMB: 31000, MemAvailMB: 25000, Online: true, Features: []string{"linux", "gpu"}}
	mac := model.Machine{Name: "build-mac", Link: true, OS: "darwin", Cores: 10, MemTotalMB: 16000, MemAvailMB: 12000, Online: true, Features: []string{"darwin", "macos-vm"}}
	for _, m := range []model.Machine{gpubox, mac} {
		j := model.Job{Here: true, Submitter: m.Name, WorkDir: "/work/app", Needs: model.Needs{Cores: 2, MemMB: 2048}}
		if err := placeByNeeds(&j); err != nil {
			t.Fatal(err)
		}
		if !sched.MachineFitsStatic(m, j, j.Needs, now) {
			t.Fatalf("a here-job from %s didn't fit it: %s", m.Name, sched.ExplainRefusal(m, sched.MachineUsage{}, j, j.Needs, now))
		}
		if sched.MachineFitsStatic(local, j, j.Needs, now) {
			t.Fatalf("a here-job from %s moved to the coordinator's machine", m.Name)
		}
	}
	// Without --here, an unshipped checkout still never leaves the coordinator.
	plain := model.Job{WorkDir: "/work/app", Needs: model.Needs{Cores: 1, MemMB: 512}}
	if sched.MachineFitsStatic(gpubox, plain, plain.Needs, now) {
		t.Fatal("a job with no snapshot went to another machine")
	}
}
