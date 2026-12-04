package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// takt run runs a job in place only when no coordinator answered: never
// over a refusal, never on a machine that isn't part of a fleet, and never
// when --machine names another machine.
func TestRunHereOnlyWithoutCoordinator(t *testing.T) {
	_, unreachable := coord.NewClient(t.TempDir()).Submit(context.Background(), model.Job{Command: "true"})
	if !coord.Unreachable(unreachable) {
		t.Fatalf("no coordinator listening: %v", unreachable)
	}
	refused := &coord.RefusedError{Method: "POST", Path: "/submit", Status: 409, Msg: "this job runs here on box, can't go to win: leave --machine out"}
	here := []string{"box", "box-joined"}
	for _, c := range []struct {
		name string
		err  error
		pin  string
		want bool
	}{
		{"unreachable", unreachable, "", true},
		{"unreachable, pinned here", unreachable, "box-joined", true},
		{"unreachable, pinned elsewhere", unreachable, "win", false},
		{"refused", refused, "", false},
		{"refused, pinned elsewhere", refused, "win", false},
		{"refused, wrapped", fmt.Errorf("submit: %w", refused), "", false},
		{"version skew", &coord.SkewError{Client: "2", Coordinator: "1", What: `the field "submitter_pid"`, Refused: &coord.RefusedError{Method: "POST", Path: "/submit", Status: 400, Msg: `json: unknown field "submitter_pid"`}}, "", false},
		{"not joined", coord.ErrNotJoined, "", false},
	} {
		if got := runHereWithoutCoordinator(c.err, c.pin, here); got != c.want {
			t.Errorf("%s: run here = %v, want %v", c.name, got, c.want)
		}
	}
}

// With the coordinator off, takt run printed the dial errors, an internal
// URL, the same address twice and "mem=0MB". It says one line: which
// coordinator, once, and a memory cap only when there is one; -v adds the
// details. Doctor names it too.
func TestRunsHereLineNamesTheCoordinatorOnce(t *testing.T) {
	cfg := link.WorkerConfig{URL: "https://127.0.0.1:1", URLs: []string{"https://127.0.0.1:1", "https://127.0.0.1:1"},
		Token: "t", Pin: "sha256//x", Name: "w", Coordinator: "fresh-debian"}
	_, err := coord.NewRemoteClient(cfg).Submit(context.Background(), model.Job{Command: "true"})
	if !coord.Unreachable(err) {
		t.Fatalf("no coordinator listening: %v", err)
	}
	line := runsHereLine(err, 0, false)
	if line != "takt: the coordinator (fresh-debian, 127.0.0.1) doesn't answer, so this job runs here." {
		t.Fatalf("%q", line)
	}
	if line = runsHereLine(err, 2048, false); !strings.HasSuffix(line, "runs here, under a 2 GB memory cap.") {
		t.Fatalf("with a cap: %q", line)
	}
	if line = runsHereLine(err, 0, true); !strings.Contains(line, "\ntakt: connect to takt coordinator") || strings.Contains(line, "https://127.0.0.1:1, https://127.0.0.1:1") {
		t.Fatalf("verbose: %q", line)
	}
	if got := noAnswerMessage(err); got != "The coordinator (fresh-debian, 127.0.0.1) doesn't answer." {
		t.Fatalf("doctor: %q", got)
	}
	// Reached by a name of its own: the name once.
	cfg.URL, cfg.URLs = "https://fresh-debian.invalid:1", nil
	_, err = coord.NewRemoteClient(cfg).Submit(context.Background(), model.Job{Command: "true"})
	if got := noAnswerMessage(err); got != "The coordinator (fresh-debian.invalid) doesn't answer." {
		t.Fatalf("by its own name: %q", got)
	}
	_, err = coord.NewClient(t.TempDir()).Submit(context.Background(), model.Job{Command: "true"})
	if got := noAnswerMessage(err); got != "The coordinator on this machine doesn't answer." {
		t.Fatalf("on this machine: %q", got)
	}
}
