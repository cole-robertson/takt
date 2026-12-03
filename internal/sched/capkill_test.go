package sched

import (
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

// A run killed at its 3G cap peaked at 3G because that was its cap: the
// hint for a later over-ask says so, and asks a step above the cap, which
// is what omitting --mem now reserves, never the cap again.
func TestOverAskHintAfterACapKillAsksAStepAboveTheCap(t *testing.T) {
	hist := map[string]model.HistoryStats{
		"suite\x00a": {Project: "app", Kind: "suite", Machine: "a", Samples: 2, SizeRuns: 2, PeakMemMB: 1536, P95MemMB: 1536},
		"suite\x00b": {Project: "app", Kind: "suite", Machine: "b", SizeRuns: 1, PeakMemMB: 3072, P95MemMB: 3072, CapKillMB: 3072},
	}
	j := model.Job{Project: "app", Kind: "suite", Needs: model.Needs{MemMB: 8192}}
	if learned, _, _, _ := LearnedNeeds(j, hist); learned != 4608 {
		t.Fatalf("learned %dMB after a 3G cap kill, want 4608 (1.5x)", learned)
	}
	hint := OverAskHint(j, hist)
	for _, want := range []string{"stopped at its 3 GB memory cap", "ask --mem 5G", "Takt reserves 4.5 GB"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint %q lacks %q", hint, want)
		}
	}
	if strings.Contains(hint, "peaked") {
		t.Fatalf("hint gives the cap as the peak: %q", hint)
	}
	// A passing run that used more than the cap a run was killed at is a
	// real peak again.
	hist["suite\x00c"] = model.HistoryStats{Project: "app", Kind: "suite", Machine: "c", Samples: 1, SizeRuns: 1, PeakMemMB: 3584, P95MemMB: 3584}
	if hint := OverAskHint(model.Job{Project: "app", Kind: "suite", Needs: model.Needs{MemMB: 12288}}, hist); !strings.Contains(hint, "peaked at 3.5G") {
		t.Fatalf("hint %q", hint)
	}
}

func TestCapKillStep(t *testing.T) {
	for capMB, want := range map[int]int{3072: 4608, 2048: 3072, 512: 1024, 6144: 9216} {
		if got := CapKillStep(capMB); got != want {
			t.Errorf("CapKillStep(%d) = %d, want %d", capMB, got, want)
		}
	}
}
