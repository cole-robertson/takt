package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func desktop(on bool) *bool { return &on }

func TestDesktopModeKeepsCoresAndMemoryForThePerson(t *testing.T) {
	cases := []struct {
		cores, want int
	}{{24, 6}, {12, 3}, {8, 2}, {4, 2}, {2, 1}, {1, 0}}
	for _, c := range cases {
		m := model.Machine{Cores: c.cores, Desktop: desktop(true)}
		if got := DesktopCores(m); got != c.want {
			t.Errorf("%d cores in Desktop mode keep %d, want %d", c.cores, got, c.want)
		}
	}
	if got := DesktopCores(model.Machine{Cores: 24}); got != 0 {
		t.Errorf("a machine not in Desktop mode keeps %d cores", got)
	}

	now := time.Now()
	job := model.Job{ID: "j", Kind: "build"}
	m := model.Machine{Name: "zenbook", Cores: 24, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Desktop: desktop(true)}

	// 18 of 24 cores are bookable: 16 reserved leaves 2, so a 2-core job fits
	// and a 4-core one only overcommits.
	if !MachineFitsNow(m, usage{cores: 16}, job, model.Needs{Cores: 2, MemMB: 1024}, now) {
		t.Fatal("2 of the 18 bookable cores free didn't take a 2-core job")
	}
	if !overcommits(m, usage{cores: 16}, 4) {
		t.Fatal("16+4 cores on a Desktop machine that books 18 didn't count as overcommitting")
	}
	if overcommits(model.Machine{Cores: 24}, usage{cores: 16}, 4) {
		t.Fatal("16+4 of 24 cores overcommitted without Desktop mode")
	}

	// Overcommitting stops at the bookable share of measured CPU (75%), not 85%.
	m.CPUUsePct = 60
	if MachineFitsNow(m, usage{cores: 18}, job, model.Needs{Cores: 4, MemMB: 1024}, now) {
		t.Fatal("a Desktop machine at 60% CPU took 4 more cores, past 75%")
	}
	plain := m
	plain.Desktop = desktop(false)
	if !MachineFitsNow(plain, usage{cores: 24}, job, model.Needs{Cores: 4, MemMB: 1024}, now) {
		t.Fatal("without Desktop mode 60% CPU plus 4 of 24 cores should still fit under 85%")
	}
	// Refusals check the elastic half (2 cores): 70% + 8% is past 75%.
	m.CPUUsePct = 70
	if got := ExplainRefusal(m, MachineUsage{Cores: 18}, job, model.Needs{Cores: 4, MemMB: 1024}, now); !strings.Contains(got, "0 of 24 cores free") || !strings.Contains(got, "6 more kept for its desktop") {
		t.Fatalf("refusal %q doesn't say the desktop keeps 6 cores", got)
	}

	// 4 GB stays unbooked, and free.
	m.CPUUsePct = 10
	if MachineFitsNow(m, usage{memMB: 26000}, job, model.Needs{Cores: 1, MemMB: 4096}, now) {
		t.Fatal("a Desktop machine booked into the 4 GB it keeps")
	}
	if !MachineFitsNow(plain, usage{memMB: 26000}, job, model.Needs{Cores: 1, MemMB: 4096}, now) {
		t.Fatal("without Desktop mode 6.7 GB unbooked should take a 4 GB job")
	}
	m.MemAvailMB = 7000
	if MachineFitsNow(m, usage{}, job, model.Needs{Cores: 1, MemMB: 4096}, now) {
		t.Fatal("a Desktop machine with 7 GB free took a 4 GB job, leaving under 4 GB")
	}
	if got := ExplainRefusal(m, MachineUsage{}, job, model.Needs{Cores: 1, MemMB: 4096}, now); !strings.Contains(got, "plus 4 GB kept for its desktop") {
		t.Fatalf("refusal %q doesn't keep 4 GB free", got)
	}

	// A job bigger than what a small Desktop machine books never fits there.
	small := model.Machine{Name: "air", Cores: 4, MemTotalMB: 8192, MemAvailMB: 8000, Online: true, Laptop: true}
	if MachineFitsStatic(small, job, model.Needs{Cores: 6, MemMB: 1024}, now) {
		t.Fatal("a 4-core laptop keeping 2 took a job needing at least 3")
	}
	if got := ExplainRefusal(small, MachineUsage{}, job, model.Needs{Cores: 6, MemMB: 1024}, now); !strings.Contains(got, "keeps 2 for its desktop") {
		t.Fatalf("refusal %q", got)
	}
}

func TestDesktopModeDefaultsOnForLaptopsOnly(t *testing.T) {
	if !(model.Machine{Laptop: true}).DesktopMode() {
		t.Fatal("a laptop nobody set is not in Desktop mode")
	}
	if (model.Machine{}).DesktopMode() {
		t.Fatal("a desktop machine nobody set is in Desktop mode")
	}
	if (model.Machine{Laptop: true, Desktop: desktop(false)}).DesktopMode() {
		t.Fatal("a laptop someone turned Desktop mode off for is still in it")
	}
	if !(model.Machine{Desktop: desktop(true)}).DesktopMode() {
		t.Fatal("a machine someone turned Desktop mode on for isn't in it")
	}
}

func TestPlanPrefersAMachineNobodySitsAt(t *testing.T) {
	now := time.Now()
	zen := model.Machine{Name: "zenbook", Cores: 24, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Laptop: true, Features: []string{"linux"}}
	flow := model.Machine{Name: "flow", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Features: []string{"linux"}}
	j := model.Job{ID: "j1", Kind: "build", State: model.StateQueued, SnapshotRef: "refs/x", Needs: model.Needs{Cores: 10, MemMB: 2048}, CreatedAt: now}
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{zen, flow}, Queued: []model.Job{j}})
	if len(acts) != 1 || acts[0].Kind != ActionStart {
		t.Fatalf("actions %+v", acts)
	}
	// zenbook books 18 of 24 and flow 12 of 12; after 10 cores zenbook has
	// 8 of 24 left and flow 2 of 12, so zenbook still wins on room, but with
	// 17 booked already it must not overcommit while flow fits.
	if acts[0].Machine != "zenbook" {
		t.Fatalf("placed on %s, want zenbook (more room even after its desktop share)", acts[0].Machine)
	}
	running := model.Job{ID: "r", Kind: "build", State: model.StateRunning, Machine: "zenbook", Needs: model.Needs{Cores: 17, MemMB: 1024}}
	acts = Plan(Snapshot{Now: now, Machines: []model.Machine{zen, flow}, Running: []model.Job{running}, Queued: []model.Job{j}})
	if len(acts) != 1 || acts[0].Machine != "flow" {
		t.Fatalf("with 17 of zenbook's 18 bookable cores reserved, placed %+v, want flow", acts)
	}
}
