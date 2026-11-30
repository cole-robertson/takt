package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Interactive mode was called Desktop mode and stored as "desktop": a
// machine saved then keeps its setting, and one saved now uses the new key.
func TestAMachineStoredWithDesktopKeepsItsInteractiveSetting(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "takt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`INSERT INTO machines (name, ssh_host, data) VALUES (?, '', ?), (?, '', ?)`,
		"laptop", `{"name":"laptop","ssh_host":"","os":"linux","laptop":true,"desktop":false}`,
		"box", `{"name":"box","ssh_host":"","os":"linux","desktop":true}`); err != nil {
		t.Fatal(err)
	}
	m, _, err := s.GetMachine("laptop")
	if err != nil || m.Interactive == nil || *m.Interactive || m.InteractiveMode() {
		t.Fatalf("laptop: %+v %v", m.Interactive, err)
	}
	ms, err := s.ListMachines()
	if err != nil || len(ms) != 2 || ms[0].Name != "box" || !ms[0].InteractiveMode() {
		t.Fatalf("list: %+v %v", ms, err)
	}
	if err := s.UpsertMachine(ms[0]); err != nil {
		t.Fatal(err)
	}
	var raw string
	_ = s.db.QueryRow(`SELECT data FROM machines WHERE name = 'box'`).Scan(&raw)
	if !strings.Contains(raw, `"interactive":true`) || strings.Contains(raw, `"desktop"`) {
		t.Fatalf("saved as %s", raw)
	}
}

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
