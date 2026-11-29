package worker

import (
	"reflect"
	"testing"
	"time"
)

func TestLoadStaticProbeServesFreshCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TAKT_PROBE_NO_CACHE", "")
	cached := staticProbe{Key: staticProbeKey(), At: time.Now(), Features: []string{"cached-feature"}, Tools: []string{"cached-tool"}, PkgManager: "cachedpm"}
	writeStaticProbe(staticProbeCachePath(), cached)
	got := loadStaticProbe()
	if !reflect.DeepEqual(got.Features, cached.Features) || !reflect.DeepEqual(got.Tools, cached.Tools) || got.PkgManager != "cachedpm" {
		t.Fatalf("expected cached static probe, got %+v", got)
	}
}

func TestLoadStaticProbeRecomputesForOtherBinary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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
