package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A machine joined --not-used holds its own --here jobs too, as documented
// (Run jobs here off holds every job there). The job said only "waits for
// fresh to be used again", and its person waited with no idea what to do:
// it names the command that turns the machine on.
func TestAHereJobOnANotUsedMachineSaysHowToTurnItOn(t *testing.T) {
	now := time.Now()
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", Coordinator: true, OS: "linux", Cores: 24, MemTotalMB: 61440, MemAvailMB: 50000, Online: true, Features: []string{"linux", "docker"}}},
		{Machine: model.Machine{Name: "fresh", OS: "linux", Cores: 4, MemTotalMB: 4096, MemAvailMB: 3000, Online: true,
			Features: []string{"linux", "on:fresh"}, PausedSince: now.Add(-time.Minute)}},
	}
	here := model.Job{ID: "here", Here: true, Submitter: "fresh", Needs: model.Needs{Cores: 1, MemMB: 512, Features: []string{"on:fresh"}}}
	if !sched.StoppedFor(ms[1].Machine, here) {
		t.Fatal("a --here job ran on a machine whose Run jobs here is off")
	}
	got := explainWaitReason(here, ms, map[string]sched.Usage{}, "", nil, false, now)
	if !strings.HasPrefix(got, "waits for fresh to run jobs again") || !strings.Contains(got, "takt machine set fresh --jobs on") {
		t.Fatalf("wait reason %q", got)
	}
}
