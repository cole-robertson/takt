package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A one-minute suite went to a Mac's Linux VM with room, and spent minutes
// building its image there, while the machine that had the image was full
// for a moment. A job known to be shorter than a build prefers a machine
// with its image, waits a while for one, and builds only once it has
// waited as long as a build would take.
func TestAShortJobGoesWhereItsImageIsReady(t *testing.T) {
	now := time.Now()
	docker := &model.DockerEngine{Platform: "linux/amd64", CPUs: 12, MemMB: 32768}
	box := model.Machine{Name: "box", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Docker: docker}
	vm := model.Machine{Name: "vm", OS: "linux", Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000, Online: true, Docker: docker}
	warm := map[string]map[string]bool{"takt/app": {"box": true}}
	hist := map[string]model.HistoryStats{"suite\x00box": {Project: "app", Kind: "suite", Machine: "box", Samples: 5, P50Sec: 60}}
	job := func(created time.Time) model.Job {
		return model.Job{ID: "j", Project: "app", Kind: "suite", RepoID: "app", SnapshotRef: "refs/takt/j", Priority: model.PriorityCheck,
			State: model.StateQueued, Needs: model.Needs{Cores: 2, MemMB: 2048}, CreatedAt: created,
			Container: &model.Container{Dockerfile: "Dockerfile", Project: "app"}}
	}
	full := []model.Job{{ID: "r", Machine: "box", State: model.StateRunning, Needs: model.Needs{Cores: 24, MemMB: 31000}}}
	plan := func(j model.Job, running []model.Job, h map[string]model.HistoryStats) Action {
		acts := Plan(Snapshot{Now: now, Machines: []model.Machine{box, vm}, Running: running, Queued: []model.Job{j}, History: h, WarmImages: warm})
		if len(acts) != 1 {
			t.Fatalf("actions %+v", acts)
		}
		return acts[0]
	}

	// Both have room, the cold one more of it: the image wins for a short job.
	half := []model.Job{{ID: "r", Machine: "box", State: model.StateRunning, Needs: model.Needs{Cores: 4, MemMB: 8192}}}
	if a := plan(job(now), half, hist); a.Kind != ActionStart || a.Machine != "box" {
		t.Fatalf("short job with room on both: %+v", a)
	}
	// Only the cold one has room: it waits for the warm one, and says why.
	a := plan(job(now), full, hist)
	if a.Kind != ActionWait || !strings.Contains(a.Reason, "waits up to 3 minutes for box, which has its image ready") {
		t.Fatalf("short job, warm machine full: %+v", a)
	}
	// Once it has waited as long as a build takes, it builds.
	if a := plan(job(now.Add(-ImageBuildWait)), full, hist); a.Kind != ActionStart || a.Machine != "vm" {
		t.Fatalf("after waiting a build's time: %+v", a)
	}
	// A long job, or one Takt knows nothing of, goes where there is room.
	long := map[string]model.HistoryStats{"suite\x00box": {Project: "app", Kind: "suite", Machine: "box", Samples: 5, P50Sec: 900}}
	if a := plan(job(now), full, long); a.Kind != ActionStart || a.Machine != "vm" {
		t.Fatalf("long job: %+v", a)
	}
	if a := plan(job(now), full, nil); a.Kind != ActionStart || a.Machine != "vm" {
		t.Fatalf("job without history: %+v", a)
	}
}
