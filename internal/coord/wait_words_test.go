package coord

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/sched"
)

// A full fleet: chalk (the coordinator's machine), flow and a Mac whose
// Linux VM is full.
func fullFleet() ([]model.MachineStatus, map[string]sched.MachineUsage) {
	ms := []model.MachineStatus{
		{Machine: model.Machine{Name: "local", Hostname: "chalk", SSHHost: "local", OS: "linux", Cores: 24, CPUUsePct: 90, MemTotalMB: 61440, MemAvailMB: 40000, Online: true,
			Features: []string{"linux", "local"}, Docker: &model.DockerEngine{CPUs: 24, MemMB: 61440}}},
		{Machine: model.Machine{Name: "flow", Hostname: "flow", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 20000, Online: true,
			Features: []string{"linux"}, Docker: &model.DockerEngine{CPUs: 12, MemMB: 32768}}},
		{Machine: model.Machine{Name: "mac-mini", OS: "darwin", Link: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 9000, Online: true,
			Features: []string{"darwin", "macos-vm"}, Docker: &model.DockerEngine{CPUs: 8, MemMB: 8192}}},
	}
	usage := map[string]sched.MachineUsage{
		"local":    {Cores: 24, MemMB: 20480, Jobs: 3},
		"flow":     {Cores: 12, MemMB: 8192, Jobs: 2},
		"mac-mini": {VMMemMB: 8192, Jobs: 2},
	}
	return ms, usage
}

func TestWaitReasonNamesEveryMachineByItsName(t *testing.T) {
	now := time.Now()
	ms, usage := fullFleet()
	j := model.Job{ID: "j", Kind: "k", Container: &model.Container{Source: "Dockerfile"}, Needs: model.Needs{Cores: 12, MemMB: 4096}}
	why, room := waitReason(j, ms, usage, "", nil, false, now)
	want := "chalk: 0 of 24 cores free (needs 6) · flow: 0 of 12 cores free · mac-mini: Linux VM has 0 of 8 GB memory free (needs 4 GB)"
	if why != want {
		t.Fatalf("wait reason\n got %q\nwant %q", why, want)
	}
	if strings.Contains(why, "more)") || strings.Contains(why, "local") {
		t.Fatalf("wait reason %q hides machines or says local", why)
	}
	if want := "chalk: 0 of 24 cores free · flow: 0 of 12 cores free · mac-mini: Linux VM has 0 of 8 GB memory free"; room != want {
		t.Fatalf("room\n got %q\nwant %q", room, want)
	}
	// A machine that can't take it as things are comes last, in short, and
	// isn't room that frees up.
	ms = append(ms, model.MachineStatus{Machine: model.Machine{Name: "thinkpad", OS: "linux", Cores: 16, MemTotalMB: 32768, Online: true,
		Features: []string{"linux"}, Docker: &model.DockerEngine{CPUs: 16, MemMB: 32768}, PausedSince: now.Add(-time.Hour)}})
	whyAll, roomAll := waitReason(j, ms, usage, "", nil, false, now)
	if !strings.HasPrefix(whyAll, want+" · thinkpad: stopped since ") || strings.Contains(whyAll, "again") || roomAll != room {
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
	canary := model.Job{ID: "c", Kind: "canary", PinMachine: "mac-mini", Container: &model.Container{Source: "Dockerfile"}, Needs: model.Needs{Cores: 2, MemMB: 4096}}
	if err := placeByNeeds(&canary); err != nil {
		t.Fatal(err)
	}
	why, room := waitReason(canary, ms, usage, "", nil, false, now)
	if why != "waits for mac-mini: its Linux VM has 0 of 8 GB memory free, needs 4 GB" || room != "" {
		t.Fatalf("pinned wait reason %q, room %q", why, room)
	}
	if strings.Count(why, "mac-mini") != 1 {
		t.Fatalf("%q names mac-mini more than once", why)
	}
	// --here on the coordinator's machine names it by its hostname.
	here := model.Job{ID: "h", Kind: "check", Here: true, Needs: model.Needs{Cores: 12, MemMB: 4096}}
	if err := placeByNeeds(&here); err != nil {
		t.Fatal(err)
	}
	if why, _ := waitReason(here, ms, usage, "", nil, false, now); why != "waits for chalk: 0 of 24 cores free, needs 6" {
		t.Fatalf("here wait reason %q", why)
	}
	// A feature only one machine has stays in the reason.
	ms[1].Features = append(ms[1].Features, "cuda")
	gpu := model.Job{ID: "g", Kind: "train", Needs: model.Needs{Cores: 4, MemMB: 4096, Features: []string{"cuda"}}}
	if why, room := waitReason(gpu, ms, usage, "", nil, false, now); why != "needs cuda; waits for flow: 0 of 12 cores free, needs 2" || room != "" {
		t.Fatalf("feature wait reason %q, room %q", why, room)
	}
	// Pinned to a machine that is away: what it is doing, not "no online machine".
	ms[2].Online = false
	if why, _ := waitReason(canary, ms, usage, "", nil, false, now); why != "waits for mac-mini: offline" {
		t.Fatalf("pinned to an offline machine: %q", why)
	}
}
