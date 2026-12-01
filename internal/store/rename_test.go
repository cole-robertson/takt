package store

import (
	"path/filepath"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// The coordinator's own machine was "local" before its worker joined like
// any other: its jobs, history, images, events and settings move to the
// worker's name, and what the machine is like comes from the new record.
func TestRenamingAMachineMovesEverythingItOwns(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "takt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.UpsertMachine(model.Machine{Name: "local", Cores: 8, AutoSleep: true, PausedSince: now}))
	must(s.UpsertMachine(model.Machine{Name: "workstation", Cores: 24, Coordinator: true}))
	must(s.SaveJob(model.Job{ID: "j1", State: model.StateRunning, Machine: "local", CreatedAt: now}))
	must(s.RecordRun(Run{Project: "app", Kind: "check", Machine: "local", DurationSec: 60, Outcome: "done", At: now}))
	must(s.RecordImageUse("takt/app", "abc", "local", false, now))
	must(s.RecordImageUse("takt/app", "abc", "workstation", true, now))
	_, err = s.AddEvent(model.Event{Machine: "local", Kind: "image", Text: "built", At: now})
	must(err)

	must(s.RenameMachine("local", "workstation"))

	if _, ok, _ := s.GetMachine("local"); ok {
		t.Fatal(`"local" is still there`)
	}
	m, _, _ := s.GetMachine("workstation")
	if m.Cores != 24 || !m.Coordinator || !m.AutoSleep || !m.Paused() {
		t.Fatalf("workstation: %+v", m)
	}
	if j, _, _ := s.GetJob("j1"); j.Machine != "workstation" {
		t.Fatalf("job on %q", j.Machine)
	}
	if runs := s.historyRows(t, "workstation"); runs != 1 {
		t.Fatalf("%d history runs moved", runs)
	}
	warm, _ := s.WarmImages()
	if len(warm["takt/app"]) != 1 || !warm["takt/app"]["workstation"] {
		t.Fatalf("images: %v", warm)
	}
	if evs, _ := s.ListEvents(10); len(evs) != 1 || evs[0].Machine != "workstation" {
		t.Fatalf("events: %+v", evs)
	}
}

func (s *Store) historyRows(t *testing.T, machine string) int {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM job_history WHERE machine = ?`, machine).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
