package sched

import (
	"fmt"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/store"
)

func TestPlacementSpreadsToTheMachineWithTheMostLeft(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{
		{Name: "workstation", OS: "linux", Cores: 24, MemTotalMB: 65536, MemAvailMB: 40000, Online: true},
		{Name: "gpubox", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true},
	}
	// workstation is busier: 16 of 24 cores reserved.
	running := []model.Job{{ID: "r", Machine: "workstation", State: model.StateRunning, Needs: model.Needs{Cores: 16, MemMB: 8192}}}
	job := model.Job{ID: "j1", Kind: "unit", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 4, MemMB: 4096}, CreatedAt: now}
	actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{job}})
	if len(actions) != 1 || actions[0].Kind != ActionStart || actions[0].Machine != "gpubox" {
		t.Fatalf("expected start on gpubox, the machine with the most left, got %+v", actions)
	}

	// Four jobs on two idle machines of the same size land two and two.
	idle := []model.Machine{
		{Name: "a", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true},
		{Name: "b", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true},
	}
	var queued []model.Job
	for i := range 4 {
		queued = append(queued, model.Job{ID: fmt.Sprintf("q%d", i), Kind: "unit", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 2048}, CreatedAt: now.Add(time.Duration(i) * time.Second)})
	}
	per := map[string]int{}
	for _, a := range Plan(Snapshot{Now: now, Machines: idle, Queued: queued}) {
		per[a.Machine]++
	}
	if per["a"] != 2 || per["b"] != 2 {
		t.Fatalf("expected two jobs on each machine, got %v", per)
	}
}

func TestSpreadTiesGoAwayFromTheCoordinatorsMachine(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{
		{Name: "local", SSHHost: "local", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true},
		{Name: "gpubox", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true},
	}
	job := model.Job{ID: "j", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 2048}, CreatedAt: now}
	actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{job}})
	if len(actions) != 1 || actions[0].Machine != "gpubox" {
		t.Fatalf("expected the tie to go to gpubox, not the coordinator's machine, got %+v", actions)
	}
}

func TestMachineSideConstraintsAndCooldown(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{
		{
			Name: "mba", OS: "darwin", Cores: 8, MemTotalMB: 16384, MemAvailMB: 10000, Online: true,
			Features:    []string{"browser", "ruby"},
			Constraints: model.Constraints{DenyFeatures: []string{"browser"}},
		},
		{
			Name: "cooled", OS: "linux", Cores: 16, MemTotalMB: 32768, MemAvailMB: 20000, Online: true,
			Features:      []string{"browser", "ruby"},
			CooldownUntil: now.Add(time.Minute),
		},
	}
	job := model.Job{
		ID: "j1", Kind: "browser-test", Priority: model.PriorityCheck, State: model.StateQueued,
		Needs: model.Needs{Cores: 2, MemMB: 2048, Features: []string{"browser"}}, CreatedAt: now,
	}

	actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{job}})
	if len(actions) != 0 {
		t.Fatalf("expected no placement (denied + cooldown), got %+v", actions)
	}
}

func TestMemAvailableFloorAndLearnedPeakRAM(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{
		{Name: "tight", OS: "linux", Cores: 16, MemTotalMB: 32768, MemAvailMB: 5000, MemPSI: 1.0, Online: true},
		{Name: "roomy", OS: "linux", Cores: 16, MemTotalMB: 32768, MemAvailMB: 20000, MemPSI: 1.0, Online: true},
	}
	// Agent under-declared 1024 MB, but history recorded 4096 MB peak RAM.
	history := map[string]model.HistoryStats{
		store.HistoryKey("rails-unit", "tight"): {Kind: "rails-unit", Machine: "tight", Samples: 3, P50Sec: 60, PeakMemMB: 4096},
	}
	job := model.Job{
		ID: "j1", Kind: "rails-unit", Priority: model.PriorityCheck, State: model.StateQueued,
		Needs: model.Needs{Cores: 2, MemMB: 1024}, CreatedAt: now,
	}
	// tight has 5000 MB avail < 4096 + 2048 headroom, so roomy must be chosen.
	actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{job}, History: history})
	if len(actions) != 1 || actions[0].Machine != "roomy" {
		t.Fatalf("expected placement on roomy due to MemAvailable floor + learned peak RAM, got %+v", actions)
	}
}

func TestShipWaitsForCapacityWithoutFreezingRunningJobs(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{
		{Name: "workstation", OS: "linux", Cores: 8, MemTotalMB: 32768, MemAvailMB: 16000, Online: true},
	}
	running := []model.Job{
		{ID: "old-check", Machine: "workstation", Priority: model.PriorityCheck, State: model.StateRunning, Preemptible: true, Needs: model.Needs{Cores: 4, MemMB: 4096}, StartedAt: now.Add(-8 * time.Minute)},
		{ID: "new-check", Machine: "workstation", Priority: model.PriorityCheck, State: model.StateRunning, Preemptible: true, Needs: model.Needs{Cores: 4, MemMB: 4096}, StartedAt: now.Add(-30 * time.Second)},
	}
	ship := model.Job{ID: "ship-1", Priority: model.PriorityShip, State: model.StateQueued, Needs: model.Needs{Cores: 6, MemMB: 30000}, CreatedAt: now}
	actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: []model.Job{ship}})
	if len(actions) != 0 {
		t.Fatalf("a P0 job that doesn't fit should wait without touching running jobs, got %+v", actions)
	}
}

func TestGroupFailFastSupersedeAndDedupe(t *testing.T) {
	active := []model.Job{
		{ID: "g1-a", GroupID: "g1", FailFast: true, State: model.StateFailed},
		{ID: "g1-b", GroupID: "g1", FailFast: true, State: model.StateRunning, Machine: "mba"},
		{ID: "sup-old", SupersedeKey: "branch:foo", State: model.StateRunning, Machine: "workstation"},
		{ID: "dup-1", DedupeKey: "abc123", State: model.StateRunning, Machine: "workstation"},
	}

	ff := GroupFailFast(active[0], active)
	if len(ff) != 1 || ff[0].JobID != "g1-b" || ff[0].Kind != ActionCancel {
		t.Fatalf("expected fail-fast cancel of g1-b, got %+v", ff)
	}

	sup := SupersedeTargets(model.Job{ID: "sup-new", SupersedeKey: "branch:foo"}, active)
	if len(sup) != 1 || sup[0].JobID != "sup-old" {
		t.Fatalf("expected supersede cancel of sup-old, got %+v", sup)
	}

	dup, ok := FindInFlightDuplicate(model.Job{ID: "dup-2", DedupeKey: "abc123"}, active)
	if !ok || dup.ID != "dup-1" {
		t.Fatalf("expected in-flight dedupe hit on dup-1, got %v %+v", ok, dup)
	}
	if _, ok := FindInFlightDuplicate(model.Job{ID: "dup-3", DedupeKey: "abc123", NoCache: true}, active); ok {
		t.Fatalf("expected NoCache to skip in-flight dedupe")
	}
}

func TestSmallJobDoesNotWaitBehindUnfitBigJob(t *testing.T) {
	now := time.Now()
	// Reproduce dogfood incident: local has 23/24 cores used, 43008MB reserved, 14073MB avail.
	// A big check job (8 cores, 14G) is queued ahead of a tiny 2-second job (1 core, 2G).
	machines := []model.Machine{
		{Name: "local", OS: "linux", Cores: 24, MemTotalMB: 61670, MemAvailMB: 14073, MemPSI: 0.5, Online: true, Features: []string{"linux", "local"}},
	}
	running := []model.Job{
		{ID: "r1", Machine: "local", Priority: model.PriorityCheck, State: model.StateRunning, Needs: model.Needs{Cores: 8, MemMB: 14336}, StartedAt: now.Add(-5 * time.Minute)},
		{ID: "r2", Machine: "local", Priority: model.PriorityCheck, State: model.StateRunning, Needs: model.Needs{Cores: 8, MemMB: 14336}, StartedAt: now.Add(-5 * time.Minute)},
		{ID: "r3", Machine: "local", Priority: model.PriorityCheck, State: model.StateRunning, Needs: model.Needs{Cores: 7, MemMB: 14336}, StartedAt: now.Add(-5 * time.Minute)},
	}
	queued := []model.Job{
		{ID: "big-check", Kind: "cww-ci", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 8, MemMB: 14336, Features: []string{"local"}}, CreatedAt: now.Add(-20 * time.Second)},
		{ID: "tiny-shot", Kind: "screenshot", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 1, MemMB: 2048, Features: []string{"local"}}, CreatedAt: now.Add(-10 * time.Second)},
	}

	actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: queued})
	startedTiny := false
	for _, a := range actions {
		if a.Kind == ActionStart && a.JobID == "tiny-shot" && a.Machine == "local" {
			startedTiny = true
		}
	}
	if !startedTiny {
		t.Fatalf("expected tiny-shot (1c/2G) to start immediately without waiting behind big-check, got %+v", actions)
	}
}

func TestShipDoesNotReserveWholeMachine(t *testing.T) {
	now := time.Now()
	machines := []model.Machine{
		{Name: "local", OS: "linux", Cores: 24, MemTotalMB: 61440, MemAvailMB: 36000, MemPSI: 0.4, Online: true, Features: []string{"linux", "local"}},
	}
	running := []model.Job{
		{ID: "ship-1", Kind: "cww-ci", Machine: "local", Priority: model.PriorityShip, State: model.StateRunning, Needs: model.Needs{Cores: 8, MemMB: 14336, Features: []string{"local"}}, StartedAt: now.Add(-2 * time.Minute)},
	}
	queued := []model.Job{
		{ID: "chk-1", Kind: "unit-1", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"local"}}, CreatedAt: now.Add(-30 * time.Second)},
		{ID: "chk-2", Kind: "unit-2", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 1, MemMB: 3072, Features: []string{"local"}}, CreatedAt: now.Add(-20 * time.Second)},
		{ID: "chk-3", Kind: "ci-half", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 8, MemMB: 14336, Features: []string{"local"}}, CreatedAt: now.Add(-10 * time.Second)},
	}
	actions := Plan(Snapshot{Now: now, Machines: machines, Running: running, Queued: queued})
	started := map[string]bool{}
	for _, a := range actions {
		if a.Kind == ActionStart && a.Machine == "local" {
			started[a.JobID] = true
		}
	}
	for _, id := range []string{"chk-1", "chk-2", "chk-3"} {
		if !started[id] {
			t.Fatalf("expected %s to start alongside running 8c ship job on 24c local, got actions=%+v", id, actions)
		}
	}
}

func TestExplainRefusalNamesRealCheck(t *testing.T) {
	now := time.Now()
	m := model.Machine{Name: "local", Cores: 24, MemTotalMB: 61440, MemAvailMB: 30000, MemPSI: 18.0, Online: true, Features: []string{"local"}}
	j := model.Job{ID: "j1", Priority: model.PriorityCheck, Needs: model.Needs{Cores: 2, MemMB: 4096, Features: []string{"local"}}}
	if got := ExplainRefusal(m, MachineUsage{Cores: 8, MemMB: 14336}, j, j.Needs, now); got != "memory pressure 18%" {
		t.Fatalf("expected memory pressure reason, got %q", got)
	}
	m.MemPSI = 0.2
	m.MemAvailMB = 3000
	if got := ExplainRefusal(m, MachineUsage{Cores: 8, MemMB: 14336}, j, j.Needs, now); got != "2.9 GB memory free right now, needs 4 GB plus 2 GB kept for the system" {
		t.Fatalf("expected low free RAM reason, got %q", got)
	}
}

func TestLearnedSizingAndOverAskHint(t *testing.T) {
	hist := map[string]model.HistoryStats{
		"unit\x00flow": {
			Project:     "chatwithwork",
			Kind:        "unit",
			Machine:     "gpubox",
			Samples:     10,
			SizeRuns:    10,
			PeakMemMB:   3174,
			P95MemMB:    3100,
			P95AvgCores: 4.2,
		},
	}
	// Omitted --mem/--cores: auto-sized from p95 + margin.
	omitted := model.Job{ID: "j1", Project: "chatwithwork", Kind: "unit"}
	effOmitted := EffectiveNeeds(omitted, hist)
	if effOmitted.MemMB != 4096 || effOmitted.Cores != 6 {
		t.Fatalf("omitted auto-sizing: got %dc/%dMB, want 6c/4096MB", effOmitted.Cores, effOmitted.MemMB)
	}
	// Over-asked 14G: admission uses learned 4G instead of blanket 14G, and OverAskHint warns.
	over := model.Job{ID: "j2", Project: "chatwithwork", Kind: "unit", Needs: model.Needs{Cores: 8, MemMB: 14336}}
	effOver := EffectiveNeeds(over, hist)
	if effOver.MemMB != 4096 {
		t.Fatalf("over-asked admission should use learned 4096MB, got %dMB", effOver.MemMB)
	}
	hint := OverAskHint(over, hist)
	if hint == "" {
		t.Fatalf("expected OverAskHint for 14G vs 3.1G peak")
	}

	// Never shrink learned size below observed peak + 25% margin even when p95 is lower.
	spiky := map[string]model.HistoryStats{
		"rest\x00local": {
			Project:   "chatwithwork",
			Kind:      "rest",
			Machine:   "local",
			Samples:   10,
			SizeRuns:  10,
			P95MemMB:  3000,
			PeakMemMB: 6144,
		},
	}
	effSpiky := EffectiveNeeds(model.Job{ID: "j3", Project: "chatwithwork", Kind: "rest", Needs: model.Needs{Cores: 6, MemMB: 14336}}, spiky)
	if effSpiky.MemMB < 7680 {
		t.Fatalf("learned size shrank below observed peak 6144 + 25%% margin: got %dMB", effSpiky.MemMB)
	}
}

func TestLeastLoadedPrefersIdleRemoteOverBusyLocal(t *testing.T) {
	now := time.Now()
	workstation := model.Machine{
		Name: "local", SSHHost: "local", Cores: 24, CPUUsePct: 75, MemTotalMB: 60000, MemAvailMB: 20000,
		Online: true, Features: []string{"linux", "local"},
	}
	gpubox := model.Machine{
		Name: "gpubox", SSHHost: "gpubox.local", Cores: 12, CPUUsePct: 5, MemTotalMB: 32000, MemAvailMB: 26000,
		Online: true, Features: []string{"linux"},
	}
	j := model.Job{ID: "j-spread", Kind: "unit", Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: 4, MemMB: 4096}}
	runningLocally := model.Job{ID: "j-busy", Machine: "local", State: model.StateRunning, Needs: model.Needs{Cores: 12, MemMB: 12000}}

	acts := Plan(Snapshot{
		Now:      now,
		Machines: []model.Machine{workstation, gpubox},
		Running:  []model.Job{runningLocally},
		Queued:   []model.Job{j},
	})
	if len(acts) != 1 || acts[0].Kind != ActionStart || acts[0].Machine != "gpubox" {
		t.Fatalf("expected idle gpubox over busy workstation, got %+v", acts)
	}
}

func TestJobWithoutSnapshotNeverPlacedOnRemoteMachine(t *testing.T) {
	now := time.Now()
	mini := model.Machine{
		Name: "build-mac", SSHHost: "build-mac.local", Cores: 10, MemTotalMB: 16000, MemAvailMB: 10000,
		Online: true, Features: []string{"darwin"},
	}
	local := model.Machine{
		Name: "local", SSHHost: "local", Cores: 24, MemTotalMB: 60000, MemAvailMB: 30000,
		Online: true, Features: []string{"linux", "local"},
	}
	// Job has a local WorkDir but no SnapshotRef: must never be placed on build-mac.
	noSnap := model.Job{ID: "j-nosnap", WorkDir: "/home/dev/Code/fastframe", Needs: model.Needs{Cores: 2, MemMB: 2048}}
	if MachineFitsStatic(mini, noSnap, noSnap.Needs, now) {
		t.Fatalf("job without snapshot must not fit remote machine")
	}
	if !MachineFitsStatic(local, noSnap, noSnap.Needs, now) {
		t.Fatalf("job without snapshot should fit local machine")
	}
	// Once SnapshotRef is set, remote machine fits cleanly.
	withSnap := noSnap
	withSnap.SnapshotRef = "refs/takt/snap-123"
	if !MachineFitsStatic(mini, withSnap, withSnap.Needs, now) {
		t.Fatalf("job with snapshot should fit remote machine")
	}
}

func TestSpreadTiesGoToAMachineHoldingTheProjectsImage(t *testing.T) {
	now := time.Now()
	docker := &model.DockerEngine{Platform: "linux/amd64", CPUs: 12, MemMB: 32768}
	machines := []model.Machine{
		{Name: "a", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Docker: docker},
		{Name: "b", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Docker: docker},
	}
	job := model.Job{ID: "j", RepoID: "chatwithwork", SnapshotRef: "refs/takt/j", Priority: model.PriorityCheck, State: model.StateQueued,
		Needs: model.Needs{Cores: 2, MemMB: 2048}, CreatedAt: now,
		Container: &model.Container{Dockerfile: "Dockerfile", Project: "ChatWithWork"}}
	plan := func(warm map[string]map[string]bool) string {
		actions := Plan(Snapshot{Now: now, Machines: machines, Queued: []model.Job{job}, WarmImages: warm})
		if len(actions) != 1 {
			t.Fatalf("actions %+v", actions)
		}
		return actions[0].Machine
	}
	if got := plan(nil); got != "a" {
		t.Fatalf("without warmth the tie goes by name, got %s", got)
	}
	if got := plan(map[string]map[string]bool{"takt/chatwithwork": {"b": true}}); got != "b" {
		t.Fatalf("expected b, which holds the image, got %s", got)
	}
	if got := plan(map[string]map[string]bool{"takt/other": {"b": true}}); got != "a" {
		t.Fatalf("another project's image counted, got %s", got)
	}
	// Warmth only breaks ties: a machine with more room still wins.
	busy := []model.Job{{ID: "r", Machine: "b", State: model.StateRunning, Needs: model.Needs{Cores: 6, MemMB: 8192}}}
	actions := Plan(Snapshot{Now: now, Machines: machines, Running: busy, Queued: []model.Job{job},
		WarmImages: map[string]map[string]bool{"takt/chatwithwork": {"b": true}}})
	if len(actions) != 1 || actions[0].Machine != "a" {
		t.Fatalf("expected a, the machine with more room, got %+v", actions)
	}
}

func TestContainerJobsNeedFittingDocker(t *testing.T) {
	now := time.Now()
	n := model.Needs{Cores: 8, MemMB: 12288}
	j := model.Job{Container: &model.Container{Compose: []string{"c.yaml"}}}
	mac := model.Machine{Name: "mini", Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 14000,
		Docker: &model.DockerEngine{CPUs: 6, MemMB: 7923, Compose: true}}
	if MachineFitsStatic(mac, j, n, now) {
		t.Fatal("12G job fit an 8G Docker VM")
	}
	n.MemMB = 4096
	if !MachineFitsStatic(mac, j, n, now) {
		t.Fatal("4G job refused by the VM")
	}
	mac.Docker.Compose = false
	if MachineFitsStatic(mac, j, n, now) || ExplainRefusal(mac, MachineUsage{}, j, n, now) != "no docker compose for sidecars" {
		t.Fatal("compose job placed without compose")
	}
	mac.Docker = nil
	if MachineFitsStatic(mac, j, n, now) {
		t.Fatal("container job placed without Docker")
	}
	if !MachineFitsStatic(mac, model.Job{}, n, now) {
		t.Fatal("host job refused")
	}
}

func TestDockerVMJobsAdmitOnTheVMsMemory(t *testing.T) {
	now := time.Now()
	mac := model.Machine{Name: "mini", OS: "darwin", Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 6000,
		Docker: &model.DockerEngine{CPUs: 6, MemMB: 7923, Compose: true}}
	n := model.Needs{Cores: 4, MemMB: 7000}
	job := model.Job{Container: &model.Container{Dockerfile: "Dockerfile"}}
	if !MachineFitsNow(mac, usage{}, job, n, now) {
		t.Fatal("container job refused on the host's free memory")
	}
	if MachineFitsNow(mac, usage{vmMemMB: 2000}, job, n, now) {
		t.Fatal("VM over-committed")
	}
	if MachineFitsNow(mac, usage{}, model.Job{}, n, now) {
		t.Fatal("host job admitted past the host's free memory")
	}
}

// Only a Docker that really is a VM is called one: on a Linux box the engine is
// the host, so the reason names the machine's own limit.
func TestDockerRefusalNamesTheVMOnlyWhenThereIsOne(t *testing.T) {
	now := time.Now()
	j := model.Job{Container: &model.Container{}}
	gpubox := model.Machine{Name: "gpubox", OS: "linux", Online: true, Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000,
		Docker: &model.DockerEngine{CPUs: 12, MemMB: 31736}}
	if got := ExplainRefusal(gpubox, MachineUsage{}, j, model.Needs{Cores: 2, MemMB: 40960}, now); got != "Docker has 31 GB memory, needs 40 GB" {
		t.Fatalf("linux docker memory reason = %q", got)
	}
	if got := ExplainRefusal(gpubox, MachineUsage{}, j, model.Needs{Cores: 32, MemMB: 4096}, now); got != "Docker has 12 cores, needs 16" {
		t.Fatalf("linux docker cores reason = %q", got)
	}
	mac := model.Machine{Name: "mini", OS: "darwin", Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 14000,
		Docker: &model.DockerEngine{CPUs: 6, MemMB: 7923}}
	if got := ExplainRefusal(mac, MachineUsage{}, j, model.Needs{Cores: 2, MemMB: 12288}, now); got != "Linux VM has 7.7 GB memory, needs 12 GB" {
		t.Fatalf("mac docker VM reason = %q", got)
	}
	if got := ExplainRefusal(gpubox, MachineUsage{Cores: 10, Jobs: 2}, j, model.Needs{Cores: 8, MemMB: 4096}, now); got != "2 of 12 cores free, needs 4" {
		t.Fatalf("cores reason = %q", got)
	}
	if got := ExplainRefusal(gpubox, MachineUsage{Cores: 2, MemMB: 28672, Jobs: 2}, j, model.Needs{Cores: 2, MemMB: 8192}, now); got != "4 GB of 32 GB memory unreserved, needs 8 GB" {
		t.Fatalf("memory reason = %q", got)
	}
}
