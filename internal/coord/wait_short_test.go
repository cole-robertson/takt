package coord

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// The queue line says why a job waits in a few words; the full reason
// stays for its details.
func TestWaitShortSaysWhyInAFewWords(t *testing.T) {
	now := time.Now()
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", OS: "linux", Cores: 16, MemTotalMB: 32768, MemAvailMB: 20000, Online: true, Features: []string{"linux"}}},
		{Machine: model.Machine{Name: "server", OS: "linux", Cores: 8, MemTotalMB: 32768, MemAvailMB: 20000, Online: true, Features: []string{"linux", "cuda"}}},
		{Machine: model.Machine{Name: "builder", OS: "linux", Cores: 8, MemTotalMB: 16384, Online: false, Features: []string{"linux"}}},
	}
	usage := map[string]sched.Usage{"workstation": {Cores: 16, Jobs: 2}, "server": {Cores: 8, Jobs: 1}}
	short := func(j model.Job, waking string) string {
		return waitWordsFor(j, ms, usage, waking, nil, false, now).short
	}
	plain := model.Job{ID: "a", Kind: "k", SnapshotRef: "refs/x", Needs: model.Needs{Cores: 4, MemMB: 2048}}
	if got := short(plain, ""); got != "workstation full · server full" {
		t.Errorf("full fleet: %q", got)
	}
	gpu := plain
	gpu.Needs.Features = []string{"cuda"}
	if got := short(gpu, ""); got != "needs cuda · server full" {
		t.Errorf("cuda: %q", got)
	}
	metal := plain
	metal.Needs.Features = []string{"metal"}
	if got := short(metal, ""); got != "needs metal" {
		t.Errorf("metal: %q", got)
	}
	// One machine that could run it says why it waits, like several do.
	vmFull := sched.Refusal{State: "its Linux VM has 0 of 8 GB memory free", Busy: true}
	if got := shortState(vmFull); got != "Linux VM full" {
		t.Errorf("Linux VM full: %q", got)
	}
	lowMem := sched.Refusal{State: "34 GB memory free right now", Need: "32 GB plus 2 GB", Busy: true}
	if got := shortState(lowMem); got != "low on memory" {
		t.Errorf("live memory short: %q", got)
	}
	pinned := plain
	pinned.Needs.Features = []string{"on:builder"}
	ms[2].Features = append(ms[2].Features, "on:builder")
	if got := short(pinned, ""); got != "waits for builder" {
		t.Errorf("pinned to an offline machine: %q", got)
	}
	if got := short(plain, "waking builder (no awake machine has room)"); got != "waking builder" {
		t.Errorf("waking: %q", got)
	}
	ms[0].PausedSince, ms[1].PausedSince = now, now
	if got := short(plain, ""); got != "workstation or server stopped" {
		t.Errorf("stopped: %q", got)
	}
}
