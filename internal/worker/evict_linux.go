package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// The scratch disk holds every project's build and package caches. Nothing
// evicted them, so it filled (311 GB of Takt caches in a day). Before a job
// uses it, the worker frees space least recently used first until
// ScratchKeepFreeGB is free, never touching a cache a running job mounts or
// one used in the last few hours (a host job's cache isn't a mount).

var (
	scratchRoot       = "/mnt/scratch-disk"
	ScratchKeepFreeGB = 150
)

const recentlyUsed = 3 * time.Hour

// touchCache marks a cache directory as used now; writes deep inside it
// don't change its own time.
func touchCache(dir string) {
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
}

func scratchFreeBytes() (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(scratchRoot, &st); err != nil {
		return 0, false
	}
	return st.Bavail * uint64(st.Bsize), true
}

type cacheEntry struct {
	path string
	used time.Time
}

// scratchCaches lists the evictable caches: each cache of each project, and
// each host-mode Rust target.
func scratchCaches() []cacheEntry {
	var out []cacheEntry
	add := func(dir string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if info, err := e.Info(); err == nil && e.IsDir() {
				out = append(out, cacheEntry{filepath.Join(dir, e.Name()), info.ModTime()})
			}
		}
	}
	projects, _ := os.ReadDir(filepath.Join(scratchRoot, "takt", "cache"))
	for _, p := range projects {
		if p.IsDir() {
			add(filepath.Join(scratchRoot, "takt", "cache", p.Name()))
		}
	}
	add(filepath.Join(scratchRoot, "takt-cargo"))
	sort.Slice(out, func(i, j int) bool { return out[i].used.Before(out[j].used) })
	return out
}

// mountedByJobs is every host path a running Takt container mounts.
func mountedByJobs(ctx context.Context) map[string]bool {
	in := map[string]bool{}
	ids, err := docker(ctx, "ps", "-q", "--filter", "label=takt.job")
	if err != nil || strings.TrimSpace(ids) == "" {
		return in
	}
	args := append([]string{"inspect", "--format", "{{range .Mounts}}{{.Source}}\n{{end}}"}, strings.Fields(ids)...)
	out, _ := docker(ctx, args...)
	for _, p := range strings.Fields(out) {
		in[filepath.Clean(p)] = true
	}
	return in
}

// inUse says whether path, or anything under it, is mounted by a job.
func inUse(path string, mounted map[string]bool) bool {
	for m := range mounted {
		if m == path || strings.HasPrefix(m, path+"/") {
			return true
		}
	}
	return false
}

// removeCache deletes a cache, through a root container when a job that ran
// as root left files the worker's user can't remove.
func removeCache(ctx context.Context, path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if _, err := docker(ctx, "run", "--rm", "--user", "0", "--entrypoint", "rm", "-v", parent+":/p", "busybox:stable", "-rf", "/p/"+name); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// evictScratch frees the scratch disk down to ScratchKeepFreeGB free.
func evictScratch(out io.Writer) {
	want := uint64(ScratchKeepFreeGB) << 30
	if free, ok := scratchFreeBytes(); !ok || free >= want {
		return
	}
	_ = os.MkdirAll(filepath.Join(scratchRoot, "takt"), 0o755)
	unlock := lockFile(filepath.Join(scratchRoot, "takt", ".evict.lock"))
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	mounted := mountedByJobs(ctx)
	for _, c := range scratchCaches() {
		if free, _ := scratchFreeBytes(); free >= want {
			return
		}
		if time.Since(c.used) < recentlyUsed || inUse(c.path, mounted) {
			continue
		}
		if err := removeCache(ctx, c.path); err != nil {
			fmt.Fprintf(out, "takt: could not evict %s: %v\n", c.path, err)
			continue
		}
		fmt.Fprintf(out, "takt: evicted %s (last used %s) to keep %d GB free on %s\n", c.path, c.used.Format("Jan 2 15:04"), ScratchKeepFreeGB, scratchRoot)
	}
}
