package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// tower at 02:00 on 1 Dec showed 27 of 24 cores reserved. Every job running
// there, the two in Windows VMs included, counts against it; the --here jobs
// past 24 came in through CPU overcommit (up to 2x the cores while measured
// CPU leaves room for the job), never past a skipped fit check.
func TestJobsInAHostsWindowsVMsAndHereJobsCountOnTheHost(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 59, 48, 0, time.Local)
	local := model.Machine{Name: "local", Coordinator: true, OS: "linux", Online: true, Cores: 24,
		MemTotalMB: 61440, MemAvailMB: 40000, Features: []string{"linux", "local", "windows"}}
	// A Windows job's own VM worker dials in as a machine of its own; it
	// never takes other work, and its job is reserved on the host.
	vmWorker := model.Machine{Name: "win-9e2314a5-r1", OS: "windows", Online: true, Cores: 8,
		MemTotalMB: 16384, MemAvailMB: 15000, EphemeralJob: "zapfast", Features: []string{"windows", "local"}}
	running := []model.Job{
		{ID: "pinned", State: model.StateRunning, Machine: "local", SnapshotRef: "s", WorkDir: "/w", Needs: model.Needs{Cores: 8, MemMB: 21504}},
		{ID: "rubyllm", State: model.StateRunning, Machine: "local", VM: "Windows VM", SnapshotRef: "s", WorkDir: "/w", Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"windows"}}},
		{ID: "zapfast", State: model.StateRunning, Machine: "local", VM: "Windows VM", SnapshotRef: "s", WorkDir: "/w", Needs: model.Needs{Cores: 8, MemMB: 16384, Features: []string{"windows"}}},
		{ID: "shard", State: model.StateRunning, Machine: "local", SnapshotRef: "s", WorkDir: "/w", Needs: model.Needs{Cores: 5, MemMB: 6144}},
	}
	setupCheck := model.Job{ID: "setup-check", State: model.StateQueued, Here: true, CreatedAt: now,
		Needs: model.Needs{Cores: 3, MemMB: 4096, Features: []string{"local"}}}

	plan := func(cpu float64) []Action {
		local.CPUUsePct = cpu
		return Plan(Snapshot{Now: now, Machines: []model.Machine{local, vmWorker}, Running: running, Queued: []model.Job{setupCheck}})
	}

	// 23 of 24 reserved and the CPU busy: the 3-core --here job waits.
	if acts := plan(80); len(acts) != 0 {
		t.Fatalf("23 of 24 cores reserved at 80%% CPU, yet %+v", acts)
	}
	// With the CPU mostly idle (the zapfast VM installing build tools) it
	// overcommits to 26 of 24, on tower, as the docs say.
	acts := plan(40)
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "local" || acts[0].GrantedCores != 3 {
		t.Fatalf("got %+v, want the job overcommitting local", acts)
	}
}
