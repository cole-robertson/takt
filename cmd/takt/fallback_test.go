package main

import (
	"context"
	"fmt"
	"testing"

	"takt.now/takt/internal/coord"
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
