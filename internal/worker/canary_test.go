//go:build !windows

package worker

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCanaryJobsNeverFallBackToTheLiveBuild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("TAKT_CACHE_DIR", "") // a job's own cache (TAKT_CACHE_DIR) would hold, and keep, the fakes
	if _, err := canaryExecutable("0.1.0+abc1234"); err == nil || !strings.Contains(err.Error(), "isn't on this machine") {
		t.Fatalf("missing canary build: %v", err)
	}
	if _, err := canaryExecutable("../../bin/sh"); err == nil {
		t.Fatal("a path passed as a canary version")
	}
}

// fakeBuild is a script standing in for a takt build that reports version.
func fakeBuild(t *testing.T, path, version string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	script := "#!/bin/sh\n[ \"$1 $2\" = \"worker version\" ] && echo " + version + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestFetchCanaryKeepsOnlyTheVersionItWasAskedFor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("TAKT_CACHE_DIR", "") // a job's own cache (TAKT_CACHE_DIR) would hold, and keep, the fakes
	staged := filepath.Join(CanaryStagingDir(), "takt-"+runtime.GOOS+"-"+runtime.GOARCH)

	fakeBuild(t, staged, "0.1.0+other00")
	if err := FetchCanary("0.1.0+abc1234"); err == nil || !strings.Contains(err.Error(), "says") {
		t.Fatalf("kept a build of another version: %v", err)
	}
	if _, err := os.Stat(CanaryBinary("0.1.0+abc1234")); err == nil {
		t.Fatal("a wrong build was left in place")
	}

	fakeBuild(t, staged, "0.1.0+abc1234")
	if err := FetchCanary("0.1.0+abc1234"); err != nil {
		t.Fatal(err)
	}
	if p, err := canaryExecutable("0.1.0+abc1234"); err != nil || p != CanaryBinary("0.1.0+abc1234") {
		t.Fatalf("got %q %v", p, err)
	}
}

func TestCanaryJobsFetchingAtOnceAllGetTheBuild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("TAKT_CACHE_DIR", "") // a job's own cache (TAKT_CACHE_DIR) would hold, and keep, the fakes
	staged := filepath.Join(CanaryStagingDir(), "takt-"+runtime.GOOS+"-"+runtime.GOARCH)
	fakeBuild(t, staged, "0.1.0+abc1234")
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { errs <- FetchCanary("0.1.0+abc1234") }()
	}
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("a concurrent fetch failed: %v", err)
		}
	}
	left, _ := filepath.Glob(CanaryBinary("0.1.0+abc1234") + ".*.tmp")
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}
