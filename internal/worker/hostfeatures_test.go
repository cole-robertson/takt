package worker

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A machine with Chromium and mise's Ruby shim offers browser and ruby, and
// docker brings postgres, as before the cleanup: projects ask for them.
func TestHostFeaturesFindBrowserAndShims(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	shims := filepath.Join(dir, ".local", "share", "mise", "shims")
	for _, d := range []string{bin, shims} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(bin, "chromium"), filepath.Join(shims, "ruby")} {
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", dir)
	got := appendHostFeatures([]string{"linux", "docker"})
	for _, want := range []string{"browser", "chrome", "ruby", "postgres"} {
		if !slices.Contains(got, want) {
			t.Errorf("features %v lack %q", got, want)
		}
	}
	if slices.Contains(got, "node") {
		t.Errorf("features %v offer node, which isn't installed", got)
	}
}
