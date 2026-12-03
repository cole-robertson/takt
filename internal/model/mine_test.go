package model

import (
	"strings"
	"testing"
	"time"
)

// A caller's own jobs are those from its machine and its checkout (or a
// directory in it), or those its TAKT_SESSION submitted from anywhere.
func TestCallerOwns(t *testing.T) {
	c := Caller{Dir: "/work/app"}
	for _, tc := range []struct {
		j    Job
		want bool
	}{
		{Job{WorkDir: "/work/app"}, true},
		{Job{WorkDir: "/work/app/sub"}, true},
		{Job{WorkDir: "/work/application"}, false},
		{Job{WorkDir: "/work"}, false},
		{Job{WorkDir: "/work/app", Submitter: "laptop"}, false}, // the same path on another machine
		{Job{}, false},
	} {
		if got := c.Owns(tc.j); got != tc.want {
			t.Errorf("%+v: owns %v, want %v", tc.j, got, tc.want)
		}
	}
	remote := Caller{Dir: "/work/app", Submitter: "laptop", Session: "w1"}
	if !remote.Owns(Job{WorkDir: "/work/app", Submitter: "laptop"}) {
		t.Error("a remote caller's job from its checkout")
	}
	if !remote.Owns(Job{WorkDir: "/elsewhere", Submitter: "laptop", RequestedBy: RequestedWithSession("Claude Code", "w1")}) {
		t.Error("a job of its session from elsewhere")
	}
	if remote.Owns(Job{WorkDir: "/elsewhere", Submitter: "laptop", RequestedBy: "Claude Code (w2)"}) {
		t.Error("another session's job")
	}
}

// Mine lists running and queued jobs first, then ended ones, newest first.
func TestCallerMine(t *testing.T) {
	now := time.Now()
	at := func(id string, ago int, state JobState, dir string) Job {
		return Job{ID: id, WorkDir: dir, State: state, CreatedAt: now.Add(-time.Duration(ago) * time.Minute)}
	}
	st := StatusSummary{
		Running: []Job{at("r-old", 9, StateRunning, "/a"), at("r-other", 1, StateRunning, "/b")},
		Queued:  []Job{at("q-new", 1, StateQueued, "/a"), at("r-old", 9, StateQueued, "/a")}, // on its way to a machine
		Recent:  []Job{at("d-old", 30, StateDone, "/a"), at("d-new", 0, StateFailed, "/a")},
	}
	var ids []string
	for _, j := range (Caller{Dir: "/a"}).Mine(st) {
		ids = append(ids, j.ID)
	}
	if got := strings.Join(ids, " "); got != "q-new r-old d-new d-old" {
		t.Errorf("mine: %s", got)
	}
}

// Another's job is named, with its project, never by its command line.
func TestJobLine(t *testing.T) {
	now := time.Now()
	j := Job{ID: "j1", Kind: "go test", Command: "go test ./... -run Secret", Project: "app", State: StateRunning,
		Machine: "box", StartedAt: now.Add(-time.Minute)}
	if got := JobLine(j, true, now); got != `j1 "go test" running on box for 1m0s` {
		t.Errorf("own: %s", got)
	}
	if got := JobLine(j, false, now); got != `j1 "go test" (app) running on box for 1m0s` {
		t.Errorf("another's: %s", got)
	}
	j.Kind = ""
	if got := JobLine(j, false, now); strings.Contains(got, "Secret") {
		t.Errorf("another's unnamed job shows its command: %s", got)
	}
	if p := j.Private(); p.Command != "" || p.Env != nil {
		t.Errorf("private: %+v", p)
	}
}
