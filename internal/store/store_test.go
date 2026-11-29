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
		_ = s.RecordHistoryFull("spotifast", "full checks", "chalk", 0.2, 40, 0.1, 0.1, "failed", now)
	}
	_ = s.RecordHistoryFull("spotifast", "full checks", "chalk", 30, 50, 0, 0, "infra", now)
	stats, _ := s.LoadHistoryStats()
	if h := stats[HistoryKey("full checks", "chalk")]; h.SizeRuns != 0 || h.PeakMemMB != 0 {
		t.Fatalf("early failures taught sizing: %+v", h)
	}
	_ = s.RecordHistoryFull("spotifast", "full checks", "chalk", 600, 14336, 0, 0, "oom", now)
	_ = s.RecordHistoryFull("spotifast", "full checks", "chalk", 300, 9000, 6, 8, "failed", now)
	stats, _ = s.LoadHistoryStats()
	if h := stats[HistoryKey("full checks", "chalk")]; h.SizeRuns != 2 || h.PeakMemMB != 14336 {
		t.Fatalf("real runs not counted: %+v", h)
	}
}
