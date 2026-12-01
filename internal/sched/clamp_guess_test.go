package sched

import (
	"strings"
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
	if n.MemMB >= DefaultMemMB || !strings.Contains(note, "hasn't seen") {
		t.Fatalf("guess not clamped: %d %q", n.MemMB, note)
	}
	asked := j
	asked.Needs.MemMB = DefaultMemMB
	if n, note := ClampNeeds([]model.Machine{m}, nil, asked, model.Needs{Cores: 1, MemMB: DefaultMemMB, Features: j.Needs.Features}, now); n.MemMB != DefaultMemMB || note != "" {
		t.Fatalf("an asked size was clamped before ClampAfter: %d %q", n.MemMB, note)
	}
}
