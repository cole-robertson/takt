package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A container job waited "no Docker daemon" for half an hour on a machine
// whose worker said what was wrong and how to fix it: the wait line now
// says it too.
func TestAContainerJobWaitingForDockerNamesTheFix(t *testing.T) {
	now := time.Now()
	m := linuxDocker("fresh")
	m.Docker = nil
	m.Readiness = []model.ReadyItem{{What: "Docker", Detail: "not installed", Fix: "sudo dnf install moby-engine docker-compose docker-buildx, then sudo systemctl enable --now docker", Blocking: true}}
	job := containerJob("c", 2, 2048)
	why := explainRefusal(m, Usage{}, job, job.Needs, now)
	if !strings.Contains(why, "Docker: not installed") || !strings.Contains(why, "on fresh: sudo dnf install moby-engine") {
		t.Fatalf("%q", why)
	}
	m.Readiness = nil // a worker that says nothing
	if why := explainRefusal(m, Usage{}, job, job.Needs, now); !strings.Contains(why, "no Docker daemon") {
		t.Fatalf("%q", why)
	}
}
