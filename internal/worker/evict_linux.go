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

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/paths"
)

// Takt's cache directory holds every project's build and package caches,
// and nothing else would ever evict them, so they would fill its disk.
// Before a job uses them, the worker frees space least recently used first
// until keepFreePercent of that disk is free, never touching a cache a
// running job mounts or one used in the last few hours.

var (
	cacheRoot       = gitship.WorkerCacheDir
	keepFreePercent = uint64(paths.KeepFreePercent)
)

const recentlyUsed = 3 * time.Hour

// touchCache marks a cache directory as used now; writes deep inside it
// don't change its own time.
func touchCache(dir string) {
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
}

// cacheDiskSpace is the free and total bytes of the disk holding dir.
func cacheDiskSpace(dir string) (free, size uint64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), true
}

type cacheEntry struct {
	path string
	used time.Time
}

// buildCaches lists the evictable caches: each cache of each project.
func buildCaches(root string) []cacheEntry {
	var out []cacheEntry
	projects, _ := os.ReadDir(filepath.Join(root, "cache"))
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		dir := filepath.Join(root, "cache", p.Name())
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if info, err := e.Info(); err == nil && e.IsDir() {
				out = append(out, cacheEntry{filepath.Join(dir, e.Name()), info.ModTime()})
			}
		}
	}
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

// evictCaches frees the cache directory's disk until keepFreePercent of it
// is free.
func evictCaches(out io.Writer) {
	root := cacheRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return
	}
	enough := func() bool {
		free, size, ok := cacheDiskSpace(root)
		return !ok || free*100 >= size*keepFreePercent
	}
	if enough() {
		return
	}
	unlock := lockFile(filepath.Join(root, ".evict.lock"))
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	mounted := mountedByJobs(ctx)
	for _, c := range buildCaches(root) {
		if enough() {
			return
		}
		if time.Since(c.used) < recentlyUsed || inUse(c.path, mounted) {
			continue
		}
		if err := removeCache(ctx, c.path); err != nil {
			fmt.Fprintf(out, "takt: could not evict %s: %v\n", c.path, err)
			continue
		}
		fmt.Fprintf(out, "takt: evicted %s (last used %s) to keep %d%% of %s's disk free\n", c.path, c.used.Format("Jan 2 15:04"), keepFreePercent, root)
	}
}
