package worker

import (
	"reflect"
	"testing"
	"time"

	"takt.now/takt/internal/power"
)

func TestLoadStaticProbeServesFreshCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	t.Setenv("TAKT_PROBE_NO_CACHE", "")
	cached := staticProbe{Key: staticProbeKey(), At: time.Now(), Features: []string{"cached-feature"}}
	writeStaticProbe(staticProbeCachePath(), cached)
	got := loadStaticProbe()
	if !reflect.DeepEqual(got.Features, cached.Features) {
		t.Fatalf("expected cached static probe, got %+v", got)
	}
}

func TestLoadStaticProbeRecomputesForOtherBinary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	t.Setenv("TAKT_PROBE_NO_CACHE", "")
	writeStaticProbe(staticProbeCachePath(), staticProbe{Key: "some-older-binary", At: time.Now(), Features: []string{"cached-feature"}})
	got := loadStaticProbe()
	for _, f := range got.Features {
		if f == "cached-feature" {
			t.Fatalf("served a cache written by another binary: %+v", got)
		}
	}
	again, ok := readStaticProbe(staticProbeCachePath())
	if !ok || again.Key != staticProbeKey() {
		t.Fatalf("recomputed probe was not cached: %+v", again)
	}
}

func TestLoadStaticProbeRefreshesStaleCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	t.Setenv("TAKT_PROBE_NO_CACHE", "")
	old := time.Now().Add(-StaticProbeTTL - time.Minute)
	writeStaticProbe(staticProbeCachePath(), staticProbe{Key: staticProbeKey(), At: old, Features: []string{"cached-feature"}})
	got := loadStaticProbe()
	if len(got.Features) != 1 || got.Features[0] != "cached-feature" {
		t.Fatalf("stale cache should still be served while refreshing, got %+v", got)
	}
	// Under `go test` the refresh runs inline, so the file is fresh now.
	again, _ := readStaticProbe(staticProbeCachePath())
	if !again.At.After(old) {
		t.Fatalf("stale cache was not refreshed: %+v", again)
	}
}

func TestParsePSSnapshot(t *testing.T) {
	rows := parsePSSnapshot("  12.5  2048 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome\n 0.0 100 launchd\nbad line\n")
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	if rows[0].CPUPct != 12.5 || rows[0].RSSKB != 2048 || rows[0].Comm != "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" {
		t.Fatalf("row 0: %+v", rows[0])
	}
}

// Installing the polkit rule on a joined machine must show up without
// restarting its worker: power is read again once its reading is
// PowerProbeTTL (2 minutes) old, and at once when the coordinator asks to
// check again.
func TestPowerIsDetectedAgainAfterItsTTLAndOnCheckAgain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	t.Setenv("TAKT_PROBE_NO_CACHE", "")
	if PowerProbeTTL > 2*time.Minute {
		t.Fatalf("power is reused for %v; read it again at least every 2 minutes", PowerProbeTTL)
	}
	canSuspend, calls := false, 0
	defer func(orig func() *power.Info) { detectPower = orig }(detectPower)
	detectPower = func() *power.Info {
		calls++
		return &power.Info{Wakeable: true, MAC: "30:c5:99:a8:ed:44", CanSuspend: canSuspend}
	}
	if p := loadPower(false); p.CanSuspend || calls != 1 {
		t.Fatalf("first reading: %+v after %d detections", p, calls)
	}
	canSuspend = true // the polkit rule went in
	if p := loadPower(false); p.CanSuspend || calls != 1 {
		t.Fatalf("a fresh reading wasn't reused: %+v after %d detections", p, calls)
	}
	if p := loadPower(true); !p.CanSuspend || calls != 2 {
		t.Fatalf("check again didn't detect again: %+v after %d detections", p, calls)
	}
	canSuspend = false
	defer func(orig time.Duration) { PowerProbeTTL = orig }(PowerProbeTTL)
	PowerProbeTTL = 0
	if p := loadPower(false); p.CanSuspend || calls != 3 {
		t.Fatalf("a reading past its TTL was reused: %+v after %d detections", p, calls)
	}
}
