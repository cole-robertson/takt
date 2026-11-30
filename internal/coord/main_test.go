package coord

import (
	"os"
	"path/filepath"
	"testing"
)

// A coordinator whose state is the default one keeps its registry in Takt's
// cache directory: tests that set TAKT_STATE_DIR would otherwise write into
// the real one of the machine running them.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "takt-coord-cache-")
	if err != nil {
		panic(err)
	}
	os.Setenv("TAKT_CACHE_DIR", dir)
	// The coordinator's own machine is this one, in this process: never
	// let a test's settings start a real Windows image build or pull here.
	os.Setenv("TAKT_WINDOWS_VMS", "off")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// The registry is rebuildable, so it lives with the cache (TAKT_CACHE_DIR
// moves it); a coordinator given a state directory of its own keeps it there.
func TestRegistryDirFollowsTheCacheDir(t *testing.T) {
	state := t.TempDir()
	t.Setenv("TAKT_STATE_DIR", state)
	t.Setenv("TAKT_CACHE_DIR", "/big/takt")
	if got := registryDir(state); got != filepath.Join("/big/takt", "registry") {
		t.Fatalf("default state: registry in %q", got)
	}
	other := t.TempDir()
	if got := registryDir(other); got != filepath.Join(other, "registry") {
		t.Fatalf("own state: registry in %q", got)
	}
}
