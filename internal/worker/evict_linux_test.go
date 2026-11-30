package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEvictionDropsTheLeastRecentlyUsedCachesButNotRecentOnes(t *testing.T) {
	root := t.TempDir()
	oldRoot, oldKeep := cacheRoot, keepFreePercent
	cacheRoot, keepFreePercent = func() string { return root }, 101 // never enough free: evict everything evictable
	defer func() { cacheRoot, keepFreePercent = oldRoot, oldKeep }()

	mk := func(rel string, age time.Duration) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Join(p, "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
		return p
	}
	oldTarget := mk("cache/app-one/cargo-target-aaa", 30*time.Hour)
	oldNpm := mk("cache/app-two/cache", 10*time.Hour)
	recent := mk("cache/app-two/cargo-target-bbb", time.Hour)
	checkout := mk("worktrees/app-one/job-1", 50*time.Hour) // not a build cache

	var out bytes.Buffer
	evictCaches(&out)
	for _, gone := range []string{oldTarget, oldNpm} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s not evicted:\n%s", gone, out.String())
		}
	}
	for _, kept := range []string{recent, checkout} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("evicted %s: %v", kept, err)
		}
	}
	if !strings.Contains(out.String(), "to keep 101% of "+root+"'s disk free") {
		t.Errorf("eviction note doesn't say what it keeps free:\n%s", out.String())
	}

	touchCache(recent)
	if info, _ := os.Stat(recent); time.Since(info.ModTime()) > time.Minute {
		t.Error("touchCache didn't mark it used")
	}
	if !inUse("/a/b", map[string]bool{"/a/b/c": true}) || inUse("/a/b", map[string]bool{"/a/bc": true}) {
		t.Error("inUse matches by path prefix only on whole components")
	}
}

// With enough of the disk free, nothing goes.
func TestEvictionLeavesCachesWhenTheDiskHasRoom(t *testing.T) {
	root := t.TempDir()
	oldRoot, oldKeep := cacheRoot, keepFreePercent
	cacheRoot, keepFreePercent = func() string { return root }, 0
	defer func() { cacheRoot, keepFreePercent = oldRoot, oldKeep }()
	old := filepath.Join(root, "cache", "app", "cache")
	_ = os.MkdirAll(old, 0o755)
	at := time.Now().Add(-100 * time.Hour)
	_ = os.Chtimes(old, at, at)
	var out bytes.Buffer
	evictCaches(&out)
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("evicted with room to spare: %v\n%s", err, out.String())
	}
}

// A Linux worker keeps build caches in Takt's cache directory, so
// TAKT_CACHE_DIR moves them with everything else Takt can rebuild.
func TestBuildCachesFollowTheCacheDir(t *testing.T) {
	big := t.TempDir()
	t.Setenv("TAKT_CACHE_DIR", big)
	if got := buildCacheDir("app"); got != filepath.Join(big, "cache", "app") {
		t.Fatalf("build cache dir %q", got)
	}
}
