package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A Mac mini case: 16 GB, but colima holds 8 GB, so about 6 GB is ever free.
func miniAndFlow() []model.Machine {
	return []model.Machine{
		{Name: "build-mac", OS: "darwin", Cores: 10, MemTotalMB: 16384, MemAvailMB: 6389, Online: true,
			Features: []string{"darwin"}, Docker: &model.DockerEngine{CPUs: 6, MemMB: 8192}},
		{Name: "gpubox", OS: "linux", Cores: 12, MemTotalMB: 31736, MemAvailMB: 27260, Online: true, Features: []string{"linux"}},
	}
}

func TestRequestBeyondEveryEligibleMachineRunsClamped(t *testing.T) {
	now := time.Now()
	job := model.Job{ID: "spotifast", Kind: "checks", Priority: model.PriorityCheck, State: model.StateQueued,
		Needs: model.Needs{Cores: 8, MemMB: 10240, Features: []string{"darwin"}}, CreatedAt: now.Add(-5 * time.Hour)}

	actions := Plan(Snapshot{Now: now, Machines: miniAndFlow(), Queued: []model.Job{job}})
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "build-mac" {
		t.Fatalf("expected a clamped start on build-mac, got %+v", actions)
	}
	a := actions[0]
	// 6389 free less 5% of 16 GB headroom, rounded down to 256 MB.
	if a.ClampMemMB != 5376 || !strings.Contains(a.ClampNote, "10240MB asked") || !strings.Contains(a.ClampNote, "build-mac") {
		t.Fatalf("clamp = %d %q", a.ClampMemMB, a.ClampNote)
	}

	// Once started, the clamp holds for its reservation and cap.
	job.MemClampMB = a.ClampMemMB
	if n := EffectiveNeeds(job, nil); n.MemMB != 5376 {
		t.Fatalf("effective mem = %d, want the clamp", n.MemMB)
	}
}

func TestRequestThatFitsAMachinesSizeWaitsBeforeClamping(t *testing.T) {
	now := time.Now()
	machines := miniAndFlow()
	machines[1].MemAvailMB = 9000 // gpubox busy with other programs for now
	job := model.Job{ID: "j", Kind: "k", Priority: model.PriorityCheck, State: model.StateQueued,
		Needs: model.Needs{Cores: 2, MemMB: 20480, Features: []string{"linux"}}, CreatedAt: now}
	if actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{job}}); len(actions) != 0 {
		t.Fatalf("a fresh job that fits gpubox's size should wait, got %+v", actions)
	}
	job.CreatedAt = now.Add(-ClampAfter)
	actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{job}})
	if len(actions) != 1 || actions[0].ClampMemMB == 0 || actions[0].Machine != "gpubox" {
		t.Fatalf("after waiting it should run clamped on gpubox, got %+v", actions)
	}
}

func TestClampCountsTaktJobsAsMemoryThatComesBack(t *testing.T) {
	now := time.Now()
	machines := miniAndFlow()[1:]
	machines[0].MemAvailMB = 15000 // 12 GB of it held by a Takt job
	running := model.Job{ID: "r", Kind: "other", State: model.StateRunning, Machine: "gpubox", Needs: model.Needs{Cores: 2, MemMB: 12288}, StartedAt: now}
	job := model.Job{ID: "j", Kind: "k", Priority: model.PriorityCheck, State: model.StateQueued,
		Needs: model.Needs{Cores: 2, MemMB: 20480}, CreatedAt: now.Add(-time.Hour)}
	// 15000 + 12288 - 1586 headroom covers 20 GB: it waits for the Takt job, unclamped.
	for _, a := range Plan(Snapshot{Now: now, Machines: machines, Running: []model.Job{running}, Queued: []model.Job{job}}) {
		if a.Kind == ActionStart || a.ClampMemMB != 0 {
			t.Fatalf("expected it to wait for the running Takt job, got %+v", a)
		}
	}
}

func TestNoClampWithoutAnEligibleMachineOnline(t *testing.T) {
	now := time.Now()
	machines := miniAndFlow()
	machines[0].Online = false
	job := model.Job{ID: "j", Kind: "k", Needs: model.Needs{Cores: 8, MemMB: 10240, Features: []string{"darwin"}}, CreatedAt: now.Add(-time.Hour)}
	n, note := ClampNeeds(machines, func(string) MachineUsage { return MachineUsage{} }, job, EffectiveNeeds(job, nil), now)
	if note != "" || n.MemMB != 10240 {
		t.Fatalf("got %d %q, want unchanged", n.MemMB, note)
	}
}

func TestCoresBeyondTwiceTheBiggestMachineAreClamped(t *testing.T) {
	now := time.Now()
	job := model.Job{ID: "j", Kind: "k", Needs: model.Needs{Cores: 64, MemMB: 1024, Features: []string{"linux"}}, CreatedAt: now}
	n, note := ClampNeeds(miniAndFlow(), func(string) MachineUsage { return MachineUsage{} }, job, EffectiveNeeds(job, nil), now)
	if n.Cores != 12 || !strings.Contains(note, "64 cores asked") {
		t.Fatalf("got %d cores, %q", n.Cores, note)
	}
}
