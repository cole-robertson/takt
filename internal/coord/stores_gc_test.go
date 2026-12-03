package coord

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A store no job used for two weeks goes, as do the stores worktrees had of
// their own before they shared their repository's; one in use by a queued
// job, or used lately, stays. A broken upload goes after a day.
func TestIdleRepositoryStoresGo(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	now := time.Now()
	day := 24 * time.Hour
	repos := filepath.Join(c.stateDir, "repos")
	store := func(id string, age time.Duration) string {
		dir := filepath.Join(repos, id+".git")
		for _, sub := range []string{"refs/takt", "objects/pack"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		ts := now.Add(-age)
		for _, p := range []string{dir, filepath.Join(dir, "refs/takt"), filepath.Join(dir, "objects/pack")} {
			_ = os.Chtimes(p, ts, ts)
		}
		return dir
	}
	idle := store("fix-pr-1738-0505b4fe", 20*day)
	recent := store("ruby_llm-1152964a", time.Hour)
	queued := store("lib-22222222", 20*day)
	if err := c.store.SaveJob(model.Job{ID: "20261203-100000-aaaaaaaa", Command: "true", State: model.StateQueued, With: []model.WithRepo{{RepoID: "lib-22222222"}}}); err != nil {
		t.Fatal(err)
	}
	stale, fresh := filepath.Join(repos, "upload-1.bundle"), filepath.Join(repos, "upload-2.bundle")
	for p, age := range map[string]time.Duration{stale: 2 * day, fresh: time.Hour} {
		_ = os.WriteFile(p, []byte("x"), 0o644)
		ts := now.Add(-age)
		_ = os.Chtimes(p, ts, ts)
	}

	gone := c.collectStores(now)
	slices.Sort(gone)
	if !slices.Equal(gone, []string{"fix-pr-1738-0505b4fe.git", "upload-1.bundle"}) {
		t.Fatalf("removed %v", gone)
	}
	for _, p := range []string{idle, stale} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s stays", p)
		}
	}
	for _, p := range []string{recent, queued, fresh} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %s", p)
		}
	}
}
