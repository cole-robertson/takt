//go:build !windows

package worker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAJobsBuildIsMeasuredAsItEnds(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cache := filepath.Join(root, "cache", "app")
	_ = os.MkdirAll(cache, 0o755)
	build := func(dir, name string, mb int) {
		if err := os.WriteFile(filepath.Join(dir, name), bytes.Repeat([]byte("takt"), mb<<18), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	job := func(build func(dir string)) (addedMB int) {
		name, release := prepareCargoTarget(ctx, cache, "img")
		defer release()
		dir := filepath.Join(cache, name)
		before, known := takeCargoTargetSize(dir)
		if idle, _ := idleCargoTargets(root); idle != 0 {
			t.Errorf("%d bytes idle with a job in the only target", idle)
		}
		build(dir)
		return leaveCargoTarget(dir, before, known)
	}
	near := func(got, want int) bool { return got >= want && got <= want+1 }

	if got := job(func(dir string) { build(dir, "a", 8) }); !near(got, 8) {
		t.Errorf("the first job added %d MB, want 8", got)
	}
	if got := job(func(dir string) { build(dir, "b", 3) }); !near(got, 3) {
		t.Errorf("the second added %d MB, want 3", got)
	}
	if got := job(func(string) {}); got != 1 {
		t.Errorf("one that built nothing added %d MB, want 1: measured, and next to nothing", got)
	}
	if got := job(func(dir string) { _ = os.Remove(filepath.Join(dir, "a")) }); got != 1 {
		t.Errorf("one that cleaned up added %d MB", got)
	}
	if idle, full := idleCargoTargets(root); !near(int(idle>>20), 3) || full {
		t.Errorf("idle: %d MB, over its cap: %v", idle>>20, full)
	}

	// A job that was cut off left no size: what the next adds isn't known,
	// and the one after it is measured again.
	_ = os.Remove(filepath.Join(cache, cargoTarget, cargoTargetSize))
	if got := job(func(dir string) { build(dir, "c", 5) }); got != 0 {
		t.Errorf("after a job that was cut off: %d MB, want 0 for not measured", got)
	}
	if got := job(func(dir string) { build(dir, "d", 2) }); !near(got, 2) {
		t.Errorf("the one after that added %d MB, want 2", got)
	}
}

// The dir's time says when a job last took it, which decides what goes
// first on a short disk; measuring it leaves that alone.
func TestMeasuringATargetKeepsItsTime(t *testing.T) {
	dir := t.TempDir()
	was := time.Now().Add(-time.Hour).Truncate(time.Second)
	_ = os.Chtimes(dir, was, was)
	leaveCargoTarget(dir, 0, true)
	if info, err := os.Stat(dir); err != nil || !info.ModTime().Equal(was) {
		t.Fatalf("last used %v, want %v (%v)", info.ModTime(), was, err)
	}
}

// A pass between the hourly ones goes by the size the last job left, and
// removes an idle target over its cap without walking any.
func TestAPassGoesByTheSizeTheLastJobLeft(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cache := filepath.Join(root, "cache", "app")
	_ = os.MkdirAll(cache, 0o755)
	name, release := prepareCargoTarget(ctx, cache, "img")
	release()
	dir := filepath.Join(cache, name)
	_ = os.WriteFile(filepath.Join(dir, cargoTargetSize), []byte("11811160064\n"), 0o644) // 11 GB
	e := &tidyEnv{now: time.Now(), root: root, cacheDisk: fakeDisk(90*gb, 100*gb, 0)}
	var log bytes.Buffer
	runTidy(ctx, []tidyStep{{list: e.cacheItems}}, &log)
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("a target of 11 GB stayed with a cap of 10: %q", log.String())
	}
}
