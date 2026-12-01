package coord

import (
	"fmt"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// The registry keeps the image builds of queued jobs (waiting ones too)
// and running ones, and lets go of a job's once it ends.
func TestTheRegistryKeepsTheImagesOfQueuedAndRunningJobs(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	built := func(hash string) *model.Container {
		return &model.Container{Dockerfile: "Dockerfile", Project: "chat with work", ImageHash: hash}
	}
	now := time.Now()
	jobs := []model.Job{
		{ID: "q", State: model.StateQueued, Container: built("aaaa"), CreatedAt: now},
		{ID: "waiting", State: model.StateQueued, WaitReason: "needs cuda", Container: built("bbbb"), CreatedAt: now},
		{ID: "r", State: model.StateRunning, Container: built("cccc"), CreatedAt: now},
		{ID: "d", State: model.StateDone, Container: built("dddd"), CreatedAt: now, EndedAt: now},
		{ID: "f", State: model.StateFailed, Container: built("eeee"), CreatedAt: now, EndedAt: now},
		{ID: "pulled", State: model.StateQueued, Container: &model.Container{Image: "ruby:3.4"}, CreatedAt: now},
		{ID: "old-client", State: model.StateQueued, Container: built(""), CreatedAt: now},
		{ID: "here", State: model.StateQueued, CreatedAt: now},
	}
	for _, j := range jobs {
		if err := c.store.SaveJob(j); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.imagesInUse()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "map[takt/chat-with-work:map[aaaa:true bbbb:true cccc:true]]" {
		t.Fatalf("in use: %v", got)
	}

	jobs[2].State, jobs[2].EndedAt = model.StateDone, now
	_ = c.store.SaveJob(jobs[2])
	got, _ = c.imagesInUse()
	if got["takt/chat-with-work"]["cccc"] {
		t.Fatalf("a finished job still keeps its image: %v", got)
	}
}
