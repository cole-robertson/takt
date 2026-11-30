package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func on(on bool) *bool { return &on }

func TestInteractiveModeKeepsCoresAndMemoryForThePerson(t *testing.T) {
	cases := []struct {
		cores, want int
	}{{24, 2}, {8, 2}, {6, 2}, {4, 1}, {2, 1}, {1, 0}}
	for _, c := range cases {
		m := model.Machine{Cores: c.cores, Interactive: on(true)}
		if got := InteractiveCores(m); got != c.want {
			t.Errorf("%d cores in Interactive mode keep %d, want %d", c.cores, got, c.want)
		}
	}
	if got := InteractiveCores(model.Machine{Cores: 24}); got != 0 {
		t.Errorf("a machine not in Interactive mode keeps %d cores", got)
	}

	now := time.Now()
	job := model.Job{ID: "j", Kind: "build"}
	m := model.Machine{Name: "laptop", Cores: 8, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Interactive: on(true)}

	// 6 of 8 cores are bookable: 4 reserved leaves 2, so a 2-core job fits
	// and a 4-core one only overcommits.
	if !MachineFitsNow(m, usage{cores: 4}, job, model.Needs{Cores: 2, MemMB: 1024}, now) {
		t.Fatal("2 of the 6 bookable cores free didn't take a 2-core job")
	}
	if !overcommits(m, usage{cores: 4}, 4) {
		t.Fatal("4+4 cores on a Interactive machine that books 6 didn't count as overcommitting")
	}
	if overcommits(model.Machine{Cores: 8}, usage{cores: 4}, 4) {
		t.Fatal("4+4 of 8 cores overcommitted without Interactive mode")
	}

	// Overcommitting stops at the bookable share of measured CPU (75% of
	// 8 cores), not at 85%.
	m.CPUUsePct = 55
	if MachineFitsNow(m, usage{cores: 6}, job, model.Needs{Cores: 2, MemMB: 1024}, now) {
		t.Fatal("a Interactive machine at 55% CPU took 2 more of 8 cores, past 75%")
	}
	plain := m
	plain.Interactive = on(false)
	if !MachineFitsNow(plain, usage{cores: 8}, job, model.Needs{Cores: 2, MemMB: 1024}, now) {
		t.Fatal("without Interactive mode 55% CPU plus 2 of 8 cores should still fit under 85%")
	}
	// Refusals check the elastic least, 1 core: 70% + 12% is past 75%.
	m.CPUUsePct = 70
	if got := ExplainRefusal(m, MachineUsage{Cores: 6}, job, model.Needs{Cores: 2, MemMB: 1024}, now); !strings.Contains(got, "0 of 8 cores free") || !strings.Contains(got, "2 more kept for interactive use") {
		t.Fatalf("refusal %q doesn't say Interactive keeps 2 cores", got)
	}

	// 4 GB stays unbooked, and free.
	m.CPUUsePct = 10
	if MachineFitsNow(m, usage{memMB: 26000}, job, model.Needs{Cores: 1, MemMB: 4096}, now) {
		t.Fatal("a Interactive machine booked into the 4 GB it keeps")
	}
	if !MachineFitsNow(plain, usage{memMB: 26000}, job, model.Needs{Cores: 1, MemMB: 4096}, now) {
		t.Fatal("without Interactive mode 6.7 GB unbooked should take a 4 GB job")
	}
	m.MemAvailMB = 7000
	if MachineFitsNow(m, usage{}, job, model.Needs{Cores: 1, MemMB: 4096}, now) {
		t.Fatal("a Interactive machine with 7 GB free took a 4 GB job, leaving under 4 GB")
	}
	if got := ExplainRefusal(m, MachineUsage{}, job, model.Needs{Cores: 1, MemMB: 4096}, now); !strings.Contains(got, "plus 4 GB kept for interactive use") {
		t.Fatalf("refusal %q doesn't keep 4 GB free", got)
	}

	// A job bigger than what a small Interactive machine books never fits there.
	small := model.Machine{Name: "small-laptop", Cores: 4, MemTotalMB: 8192, MemAvailMB: 8000, Online: true, Laptop: true}
	if MachineFitsStatic(small, job, model.Needs{Cores: 8, MemMB: 1024}, now) {
		t.Fatal("a 4-core laptop keeping 1 took a job needing at least 4")
	}
	if got := ExplainRefusal(small, MachineUsage{}, job, model.Needs{Cores: 8, MemMB: 1024}, now); !strings.Contains(got, "keeps 1 for interactive use") {
		t.Fatalf("refusal %q", got)
	}
}

func TestInteractiveModeDefaultsOnForLaptopsOnly(t *testing.T) {
	if !(model.Machine{Laptop: true}).InteractiveMode() {
		t.Fatal("a laptop nobody set is not in Interactive mode")
	}
	if (model.Machine{}).InteractiveMode() {
		t.Fatal("a desktop machine nobody set is in Interactive mode")
	}
	if (model.Machine{Laptop: true, Interactive: on(false)}).InteractiveMode() {
		t.Fatal("a laptop someone turned Interactive mode off for is still in it")
	}
	if !(model.Machine{Interactive: on(true)}).InteractiveMode() {
		t.Fatal("a machine someone turned Interactive mode on for isn't in it")
	}
}

func TestPlanLeavesTheInteractiveShareFree(t *testing.T) {
	now := time.Now()
	laptop := model.Machine{Name: "laptop", Cores: 8, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Laptop: true, Features: []string{"linux"}}
	server := model.Machine{Name: "server", Cores: 8, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Features: []string{"linux"}}
	j := model.Job{ID: "j1", Kind: "build", State: model.StateQueued, SnapshotRef: "refs/x", Needs: model.Needs{Cores: 4, MemMB: 2048}, CreatedAt: now}
	// Same size, but the laptop keeps 2 cores: the server has more room.
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{laptop, server}, Queued: []model.Job{j}})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "server" {
		t.Fatalf("placed %+v, want the server", acts)
	}
	// With the server full, the laptop takes only what fits beside its
	// 2 kept cores: 4 of its 6 bookable are reserved, so a 4-core job gets
	// an elastic 2.
	busy := model.Job{ID: "s", Kind: "build", State: model.StateRunning, Machine: "server", Needs: model.Needs{Cores: 8, MemMB: 1024}}
	held := model.Job{ID: "l", Kind: "build", State: model.StateRunning, Machine: "laptop", Needs: model.Needs{Cores: 4, MemMB: 1024}}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{laptop, server}, Running: []model.Job{busy, held}, Queued: []model.Job{j}})
	if len(acts) != 1 || acts[0].Machine != "laptop" || acts[0].GrantedCores != 2 {
		t.Fatalf("placed %+v, want 2 cores on the laptop", acts)
	}
}
