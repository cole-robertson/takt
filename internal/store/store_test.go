package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestEarlyFailuresDontTeachSizing(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "takt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	for i := 0; i < 3; i++ {
		_ = s.RecordHistoryFull("spotifast", "full checks", "workstation", 0.2, 40, 0.1, 0.1, "failed", now)
	}
	_ = s.RecordHistoryFull("spotifast", "full checks", "workstation", 30, 50, 0, 0, "infra", now)
	stats, _ := s.LoadHistoryStats()
	if h := stats[HistoryKey("full checks", "workstation")]; h.SizeRuns != 0 || h.PeakMemMB != 0 {
		t.Fatalf("early failures taught sizing: %+v", h)
	}
	_ = s.RecordHistoryFull("spotifast", "full checks", "workstation", 600, 14336, 0, 0, "oom", now)
	_ = s.RecordHistoryFull("spotifast", "full checks", "workstation", 300, 9000, 6, 8, "failed", now)
	stats, _ = s.LoadHistoryStats()
	if h := stats[HistoryKey("full checks", "workstation")]; h.SizeRuns != 2 || h.PeakMemMB != 14336 {
		t.Fatalf("real runs not counted: %+v", h)
	}
}

func TestHistoryKeepsTheHighestSidecarPeak(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "takt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	_ = s.RecordHistoryRun("cww", "rails test", "gpubox", 120, 3000, 900, 2, 4, "done", now)
	_ = s.RecordHistoryRun("cww", "rails test", "gpubox", 130, 3100, 1400, 2, 4, "done", now)
	_ = s.RecordHistoryRun("cww", "rails test", "gpubox", 2, 100, 5000, 0, 0, "failed", now) // too short to teach sizing
	h, _ := s.LoadHistoryStats()
	if got := h[HistoryKey("rails test", "gpubox")].SidecarPeakMB; got != 1400 {
		t.Fatalf("sidecar peak = %d, want 1400", got)
	}
}

func TestHistorySizesCoresByAverageAndDropsImpossibleSamples(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "takt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	_ = s.RecordHistoryRun("cww", "lint", "local", 120, 3000, 0, 1.5, 18.4, "done", now)
	_ = s.RecordHistoryRun("cww", "lint", "local", 120, 3000, 0, 122212.8, 122212.8, "done", now)
	h, err := s.LoadHistoryStats()
	if err != nil {
		t.Fatal(err)
	}
	if got := h["lint\x00local"].P95AvgCores; got != 1.5 {
		t.Fatalf("p95 average cores %.1f, want 1.5", got)
	}
}
