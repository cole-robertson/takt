package sched

import (
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/power"
)

// A Linux machine whose image had no git (Fedora and Arch cloud images)
// looked ready and lost every job sent to it: "git": executable file not
// found. Its worker now says so, and placement leaves it out of every job
// whose code reaches it with git, with the reason.
func TestAMachineWithoutGitTakesNoShippedJob(t *testing.T) {
	now := time.Now()
	noGit := linuxDocker("fresh")
	noGit.Readiness = []model.ReadyItem{{What: model.GitReadyWhat, Detail: "isn't installed", Fix: "sudo dnf install git", Blocking: true}}
	job := containerJob("c", 2, 2048)
	if MachineFitsStatic(noGit, job, job.Needs, now) {
		t.Fatal("a shipped job placed on a machine without git")
	}
	if why := explainRefusal(noGit, Usage{}, job, job.Needs, now); !strings.Contains(why, "git isn't installed") {
		t.Fatalf("%q", why)
	}
	acts := Plan(Snapshot{Now: now, Machines: []model.Machine{noGit, linuxDocker("other")}, Queued: []model.Job{job}})
	if len(acts) != 1 || acts[0].Machine != "other" {
		t.Fatalf("%+v", acts)
	}

	// A --here job runs in its folder as it is: no git needed.
	here := model.Job{ID: "h", Here: true, WorkDir: "/w", Needs: model.Needs{Cores: 1, MemMB: 512}}
	if !MachineFitsStatic(noGit, here, here.Needs, now) {
		t.Fatalf("a --here job refused: %s", explainRefusal(noGit, Usage{}, here, here.Needs, now))
	}

	// A worker too old to say has git, as before.
	old := linuxDocker("old")
	if !MachineFitsStatic(old, job, job.Needs, now) {
		t.Fatalf("refused: %s", explainRefusal(old, Usage{}, job, job.Needs, now))
	}

	// Asleep, it is never woken for a job it would lose.
	asleep := linuxDocker("sleeper")
	asleep.Online, asleep.AsleepSince, asleep.AutoSleep = false, now.Add(-time.Hour), true
	asleep.Power = &power.Info{Wakeable: true, CanSuspend: true}
	if got := wakeFor(Snapshot{Now: now, Machines: []model.Machine{asleep}}, job, job.Needs, map[string]Usage{}, now); got != "sleeper" {
		t.Fatalf("an asleep machine with git isn't woken for the job: %q", got)
	}
	asleep.Readiness = noGit.Readiness
	if got := wakeFor(Snapshot{Now: now, Machines: []model.Machine{asleep}}, job, job.Needs, map[string]Usage{}, now); got != "" {
		t.Fatalf("woken for a job it would lose: %q", got)
	}
}
