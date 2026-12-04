package sched

import (
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A job Takt has never seen gets DefaultMemMB, a guess: on a small machine
// with less free, it runs at once with what there is, instead of waiting
// ClampAfter as a size the job asked for does (a first takt run -- echo on
// a 4 GB Windows machine waited two minutes).
func TestTaktsOwnGuessIsClampedAtOnce(t *testing.T) {
	now := time.Now()
	m := model.Machine{Name: "small", OS: "windows", Online: true, Cores: 2, MemTotalMB: 4096, MemAvailMB: 2400, Features: []string{"windows"}}
	j := model.Job{ID: "j", Here: true, CreatedAt: now, Needs: model.Needs{Features: []string{"on:small"}}}
	n, note := ClampNeeds([]model.Machine{m}, nil, j, model.Needs{Cores: 1, MemMB: DefaultMemMB, Features: j.Needs.Features}, now)
	// And says nothing about it: Takt's own guess made smaller is no news.
	if n.MemMB >= DefaultMemMB || note != "" {
		t.Fatalf("guess not clamped quietly: %d %q", n.MemMB, note)
	}
	asked := j
	asked.Needs.MemMB = DefaultMemMB
	if n, note := ClampNeeds([]model.Machine{m}, nil, asked, model.Needs{Cores: 1, MemMB: DefaultMemMB, Features: j.Needs.Features}, now); n.MemMB != DefaultMemMB || note != "" {
		t.Fatalf("an asked size was clamped before ClampAfter: %d %q", n.MemMB, note)
	}
}

// A first Windows job on a 4 GB Windows machine said "4096MB asked is more
// than any eligible machine can give", though nobody asked: 4096 is a
// Windows job's least, Takt's own. It runs with what there is and says
// nothing; a size the job asked for still gets the note.
func TestASizeNobodyAskedForIsClampedQuietly(t *testing.T) {
	now := time.Now()
	m := model.Machine{Name: "takt-win", OS: "windows", Arch: "amd64", Online: true, Cores: 2, MemTotalMB: 4091, MemAvailMB: 2226, Features: []string{"windows", "amd64", "git", "powershell"}}
	j := model.Job{ID: "j", CreatedAt: now, SnapshotRef: "refs/takt/snap-1", Needs: model.Needs{Features: []string{"windows"}}}
	n, note := ClampNeeds([]model.Machine{m}, nil, j, EffectiveNeeds(j, nil), now)
	if n.MemMB >= MinWindowsVMMemMB || note != "" {
		t.Fatalf("unasked size: %d %q", n.MemMB, note)
	}
	j.Needs.MemMB = 4096
	if _, note := ClampNeeds([]model.Machine{m}, nil, j, EffectiveNeeds(j, nil), now); note == "" {
		t.Fatal("an asked size clamped without a word")
	}
}
