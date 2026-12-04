package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A full fleet: workstation (the coordinator's machine), gpubox and a Mac whose
// Linux VM is full.
func fullFleet() ([]model.MachineStatus, map[string]sched.Usage) {
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "workstation", Hostname: "workstation", Coordinator: true, OS: "linux", Cores: 24, CPUUsePct: 90, MemTotalMB: 61440, MemAvailMB: 40000, Online: true,
			Features: []string{"linux"}, Docker: &model.DockerEngine{CPUs: 24, MemMB: 61440}}},
		{Machine: model.Machine{Name: "gpubox", Hostname: "gpubox", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 20000, Online: true,
			Features: []string{"linux"}, Docker: &model.DockerEngine{CPUs: 12, MemMB: 32768}}},
		{Machine: model.Machine{Name: "build-mac", OS: "darwin", Cores: 10, MemTotalMB: 16384, MemAvailMB: 9000, Online: true,
			Features: []string{"darwin", "macos-vm"}, Docker: &model.DockerEngine{CPUs: 8, MemMB: 8192}}},
	}
	usage := map[string]sched.Usage{
		"workstation": {Cores: 24, MemMB: 20480, Jobs: 3},
		"gpubox":      {Cores: 12, MemMB: 8192, Jobs: 2},
		"build-mac":   {VMMemMB: 8192, Jobs: 2},
	}
	return ms, usage
}

func TestWaitReasonNamesEveryMachineByItsName(t *testing.T) {
	now := time.Now()
	ms, usage := fullFleet()
	j := model.Job{ID: "j", Kind: "k", Container: &model.Container{Source: "Dockerfile"}, Needs: model.Needs{Cores: 12, MemMB: 4096}}
	why, room := waitReason(j, ms, usage, "", nil, false, now)
	want := "workstation: 0 of 24 cores free (needs 6) · gpubox: 0 of 12 cores free · build-mac: Linux VM has 0 of 8 GB memory free (needs 4 GB)"
	if why != want {
		t.Fatalf("wait reason\n got %q\nwant %q", why, want)
	}
	if strings.Contains(why, "more)") || strings.Contains(why, "local") {
		t.Fatalf("wait reason %q hides machines or says local", why)
	}
	if want := "workstation: 0 of 24 cores free · gpubox: 0 of 12 cores free · build-mac: Linux VM has 0 of 8 GB memory free"; room != want {
		t.Fatalf("room\n got %q\nwant %q", room, want)
	}
	// A machine that can't take it as things are comes last, in short, and
	// isn't room that frees up.
	ms = append(ms, model.MachineStatus{Machine: model.Machine{Name: "notebook", OS: "linux", Cores: 16, MemTotalMB: 32768, Online: true,
		Features: []string{"linux"}, Docker: &model.DockerEngine{CPUs: 16, MemMB: 32768}, PausedSince: now.Add(-time.Hour)}})
	whyAll, roomAll := waitReason(j, ms, usage, "", nil, false, now)
	if !strings.HasPrefix(whyAll, want+" · notebook: jobs off since ") || strings.Contains(whyAll, "again") || roomAll != room {
		t.Fatalf("with a stopped machine: %q, room %q", whyAll, roomAll)
	}
	ms = ms[:3]
	// Another size waits for the same room: the dashboard says it once.
	small := j
	small.Needs = model.Needs{Cores: 2, MemMB: 2048}
	if _, r := waitReason(small, ms, usage, "", nil, false, now); r != room {
		t.Fatalf("a smaller job waits for other room: %q", r)
	}
}

func TestPinnedWaitReasonNamesTheMachineOnce(t *testing.T) {
	now := time.Now()
	ms, usage := fullFleet()
	canary := model.Job{ID: "c", Kind: "canary", PinMachine: "build-mac", Container: &model.Container{Source: "Dockerfile"}, Needs: model.Needs{Cores: 2, MemMB: 4096}}
	if err := placeByNeeds(&canary, "workstation"); err != nil {
		t.Fatal(err)
	}
	why, room := waitReason(canary, ms, usage, "", nil, false, now)
	if why != "waits for build-mac: its Linux VM has 0 of 8 GB memory free, needs 4 GB" || room != "" {
		t.Fatalf("pinned wait reason %q, room %q", why, room)
	}
	if strings.Count(why, "build-mac") != 1 {
		t.Fatalf("%q names build-mac more than once", why)
	}
	// --here on the coordinator's machine names it by its hostname.
	here := model.Job{ID: "h", Kind: "check", Here: true, Needs: model.Needs{Cores: 12, MemMB: 4096}}
	if err := placeByNeeds(&here, "workstation"); err != nil {
		t.Fatal(err)
	}
	if why, _ := waitReason(here, ms, usage, "", nil, false, now); why != "waits for workstation: 0 of 24 cores free, needs 6" {
		t.Fatalf("here wait reason %q", why)
	}
	// A feature only one machine has stays in the reason.
	ms[1].Features = append(ms[1].Features, "cuda")
	gpu := model.Job{ID: "g", Kind: "train", Needs: model.Needs{Cores: 4, MemMB: 4096, Features: []string{"cuda"}}}
	if why, room := waitReason(gpu, ms, usage, "", nil, false, now); why != "needs cuda; waits for gpubox: 0 of 12 cores free, needs 2" || room != "" {
		t.Fatalf("feature wait reason %q, room %q", why, room)
	}
	// Pinned to a machine that is away: what it is doing, not "no online machine".
	ms[2].Online = false
	if why, _ := waitReason(canary, ms, usage, "", nil, false, now); why != "waits for build-mac: offline" {
		t.Fatalf("pinned to an offline machine: %q", why)
	}
}
