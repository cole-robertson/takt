package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEvictionDropsTheLeastRecentlyUsedCachesButNotRecentOnes(t *testing.T) {
	root := t.TempDir()
	oldRoot, oldKeep := scratchRoot, ScratchKeepFreeGB
	scratchRoot, ScratchKeepFreeGB = root, 1<<30 // never enough free: evict everything evictable
	defer func() { scratchRoot, ScratchKeepFreeGB = oldRoot, oldKeep }()

	mk := func(rel string, age time.Duration) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Join(p, "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
		return p
	}
	oldTarget := mk("takt/cache/spotifast/cargo-target-aaa", 30*time.Hour)
	oldBranch := mk("takt-cargo/spotifast-linux-gl", 10*time.Hour)
	recent := mk("takt/cache/solco/cargo-target-bbb", time.Hour)

	var out bytes.Buffer
	evictScratch(&out)
	for _, gone := range []string{oldTarget, oldBranch} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s not evicted:\n%s", gone, out.String())
		}
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("evicted a cache used an hour ago: %v", err)
	}

	touchCache(recent)
	if info, _ := os.Stat(recent); time.Since(info.ModTime()) > time.Minute {
		t.Error("touchCache didn't mark it used")
	}
	if !inUse("/a/b", map[string]bool{"/a/b/c": true}) || inUse("/a/b", map[string]bool{"/a/bc": true}) {
		t.Error("inUse matches by path prefix only on whole components")
	}
}
