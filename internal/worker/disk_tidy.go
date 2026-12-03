package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/filelock"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/paths"
)

// The disk policy's passes and the steps every OS shares: job checkouts and
// project caches. Docker and VM images are the OS's own (disk_unix.go);
// native Windows has neither (disk_windows.go).

// diskSet gives one tidyDisk per disk, so a cache dir and Docker on the
// same disk share their budget.
type diskSet map[string]*tidyDisk

func (s diskSet) at(name, path string) *tidyDisk {
	free, size, dev, ok := statDisk(path)
	if !ok {
		return nil
	}
	if d, have := s[dev]; have {
		return d
	}
	d := &tidyDisk{name: name, free: free, size: size, stat: func() (uint64, uint64, bool) {
		f, sz, _, ok := statDisk(path)
		return f, sz, ok
	}}
	s[dev] = d
	return d
}

func lockFile(path string) func() {
	unlock, _ := filelock.Lock(path)
	return unlock
}

// checkoutItems: each job's checkout of its snapshot (worktrees/<repo>/<job>)
// and its attempts' runtime directories (their log and result). Nothing
// reads them once the job has ended and its artifacts went back, so a
// checkout goes checkoutMaxAge after the job ended and a runtime directory
// jobRecordMaxAge after, sooner under pressure, least recently used first.
// Never while an attempt of the job runs, nor within recentlyUsed of its end.
func (e *tidyEnv) checkoutItems(context.Context) []tidyItem {
	type job struct {
		ended   time.Time // when its last attempt wrote its result
		running bool
		dirs    []string // its attempts' runtime directories
	}
	jobs := map[string]*job{}
	attempts, _ := os.ReadDir(e.jobs)
	for _, a := range attempts {
		id, _, ok := splitAttemptKey(a.Name())
		info, err := a.Info()
		if !ok || err != nil || !a.IsDir() {
			continue
		}
		j := jobs[id]
		if j == nil {
			j = &job{}
			jobs[id] = j
		}
		dir := filepath.Join(e.jobs, a.Name())
		j.dirs = append(j.dirs, dir)
		if res, err := os.Stat(filepath.Join(dir, "result.json")); err == nil {
			j.ended = latest(j.ended, res.ModTime())
		} else if e.now.Sub(info.ModTime()) < jobRecordMaxAge {
			j.running = true // no result yet; one this old is a runner that died
		} else {
			j.ended = latest(j.ended, info.ModTime())
		}
	}

	var out []tidyItem
	add := func(path, what string, used time.Time, maxAge time.Duration) {
		if e.now.Sub(used) < recentlyUsed {
			return
		}
		out = append(out, tidyItem{what: what, kind: tidyCheckouts, disk: e.cacheDisk, used: used,
			expired: e.now.Sub(used) > maxAge,
			remove:  func(ctx context.Context) error { return removeCache(ctx, path) }})
	}
	repos, _ := os.ReadDir(filepath.Join(e.root, "worktrees"))
	for _, r := range repos {
		repo := filepath.Join(e.root, "worktrees", r.Name())
		checkouts, _ := os.ReadDir(repo)
		if r.IsDir() && len(checkouts) == 0 {
			_ = os.Remove(repo)
			continue
		}
		for _, c := range checkouts {
			info, err := c.Info()
			if err != nil || !c.IsDir() {
				continue
			}
			used := info.ModTime()
			if j := jobs[sanitizeUnit(c.Name())]; j != nil {
				if j.running {
					continue
				}
				used = latest(used, j.ended)
			}
			add(filepath.Join(repo, c.Name()), "the checkout of job "+c.Name(), used, checkoutMaxAge)
		}
	}
	for id, j := range jobs {
		if j.running {
			continue
		}
		for _, dir := range j.dirs {
			add(dir, "the record of job "+id+" ("+filepath.Base(dir)+")", j.ended, jobRecordMaxAge)
		}
	}
	return out
}

// mirrorItems: each repository's mirror (mirrors/<repo>.git), the snapshots
// the coordinator sent, which job checkouts are made from. One that took no
// snapshot and no checkout for mirrorMaxAge goes, with its folder of
// checkouts: a repository no longer worked on, or a store of its own that
// a worktree had before worktrees shared their repository's. Never while
// a checkout of it is left, nor under pressure before its age (rebuilding
// one ships the repository's whole history again). A bundle left half
// received by a worker that stopped goes after a day.
func (e *tidyEnv) mirrorItems(context.Context) []tidyItem {
	dir := filepath.Join(e.root, "mirrors")
	entries, _ := os.ReadDir(dir)
	var out []tidyItem
	for _, m := range entries {
		path := filepath.Join(dir, m.Name())
		if !m.IsDir() {
			info, err := m.Info()
			if err == nil && strings.HasPrefix(m.Name(), "receive-") && strings.HasSuffix(m.Name(), ".bundle") && e.now.Sub(info.ModTime()) > 24*time.Hour {
				out = append(out, tidyItem{what: "a partly received bundle " + m.Name(), kind: tidyMirrors, disk: e.cacheDisk, used: info.ModTime(), expired: true,
					remove: func(context.Context) error { return os.Remove(path) }})
			}
			continue
		}
		id, ok := strings.CutSuffix(m.Name(), ".git")
		if !ok {
			continue
		}
		checkouts := filepath.Join(e.root, "worktrees", id)
		if left, _ := os.ReadDir(checkouts); len(left) > 0 {
			continue
		}
		used := gitship.LastUsed(path)
		if e.now.Sub(used) < mirrorMaxAge {
			continue
		}
		out = append(out, tidyItem{what: "the mirror of " + id, kind: tidyMirrors, disk: e.cacheDisk, used: used, expired: true,
			remove: func(ctx context.Context) error {
				unlock := lockFile(path + ".lock")
				defer unlock()
				_ = os.Remove(checkouts)
				return removeCache(ctx, path)
			}})
	}
	return out
}

type dImage struct {
	ID      string
	Tags    []string
	Labels  map[string]string
	Created time.Time
	LastTag time.Time
}

type dContainer struct {
	ID       string
	State    string // running, exited, created, ...
	Labels   map[string]string
	ImageID  string
	Created  time.Time
	Finished time.Time
	Volumes  []string // named volumes it mounts
	Binds    []string // host paths it mounts
}

func (c dContainer) running() bool {
	return c.State == "running" || c.State == "paused" || c.State == "restarting" || c.State == "removing"
}

type dVolume struct {
	Name    string
	Labels  map[string]string
	Created time.Time
}

// dockerOps is what tidying needs from Docker; tests fake it.
type dockerOps interface {
	Images(ctx context.Context) ([]dImage, error)
	Containers(ctx context.Context) ([]dContainer, error)
	Volumes(ctx context.Context) ([]dVolume, error)
	// PruneBuildCache removes build cache unused for olderThan.
	PruneBuildCache(ctx context.Context, olderThan time.Duration) error
	RemoveImage(ctx context.Context, ref string) error
	RemoveContainer(ctx context.Context, id string) error
	RemoveVolume(ctx context.Context, name string) error
	// TaktBytes is how much of Docker's disk the policy could free (Takt's
	// images other than each project's newest, its volumes), 0 when unknown.
	TaktBytes(ctx context.Context) uint64
}

var imageVolumeRe = regexp.MustCompile(`^takt-(.+)-vol-.+$`)

// isImageVolumeCache says whether v keeps a VOLUME a project's image
// declares (imageVolumeMounts), and names the project.
func isImageVolumeCache(v dVolume) (string, bool) {
	if p := v.Labels["takt.project"]; p != "" && v.Labels["takt.cache"] != "" {
		return p, true
	}
	if m := imageVolumeRe.FindStringSubmatch(v.Name); m != nil {
		return m[1], true
	}
	return "", false
}

var cacheRoot = paths.CacheDir

type tidyEnv struct {
	now        time.Time
	root       string    // Takt's cache directory
	jobs       string    // the attempts' runtime directories (JobRuntimeDir)
	docker     dockerOps // nil: no Docker on this machine
	cacheDisk  *tidyDisk
	dockerDisk *tidyDisk
	vmDisk     *tidyDisk // where VM images live
	// ownedVM: this is a VM Takt owns, whose Docker is all Takt's.
	ownedVM bool
	// vmImages lists the VM image items of this OS (Windows on Linux, Tart on a Mac).
	vmImages func(e *tidyEnv, ctx context.Context) []tidyItem
}

func mountedVolumes(ctrs []dContainer) map[string]bool {
	m := map[string]bool{}
	for _, c := range ctrs {
		for _, v := range c.Volumes {
			m[v] = true
		}
	}
	return m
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

// cacheItems: each project's caches in the cache dir, and the volumes its
// image declares. Unused for projectCacheMaxAge they go; under pressure
// the least recently used go first. A cargo target dir from before there
// was one per project goes once the project has its one.
func (e *tidyEnv) cacheItems(ctx context.Context) []tidyItem {
	mounted := map[string]bool{}
	var ctrs []dContainer
	if e.docker != nil {
		var err error
		if ctrs, err = e.docker.Containers(ctx); err != nil {
			return nil // can't tell what running jobs mount
		}
		for _, c := range ctrs {
			if c.running() {
				for _, b := range c.Binds {
					mounted[b] = true
				}
			}
		}
	}
	var out []tidyItem
	projectUse := map[string]time.Time{}
	projects, _ := os.ReadDir(filepath.Join(e.root, "cache"))
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		dir := filepath.Join(e.root, "cache", p.Name())
		entries, _ := os.ReadDir(dir)
		if len(entries) == 0 {
			_ = os.Remove(dir)
			continue
		}
		if len(entries) == 1 && entries[0].Name() == cargoTargetLockName {
			// All its caches went: the lock of its cargo target dir is left.
			if unlock, ok := filelock.TryLock(filepath.Join(dir, cargoTargetLockName)); ok {
				_ = os.RemoveAll(dir)
				unlock()
			}
			continue
		}
		hasTarget := false
		for _, en := range entries {
			if en.Name() == "cargo-target" {
				hasTarget = true
			}
		}
		for _, en := range entries {
			info, err := en.Info()
			if err != nil || !en.IsDir() {
				continue
			}
			path := filepath.Join(dir, en.Name())
			used := info.ModTime()
			projectUse[p.Name()] = latest(projectUse[p.Name()], used)
			legacy := hasTarget && strings.HasPrefix(en.Name(), "cargo-target-")
			if inUse(path, mounted) || (!legacy && e.now.Sub(used) < recentlyUsed) {
				continue
			}
			out = append(out, tidyItem{what: path, kind: tidyCaches, disk: e.cacheDisk, used: used,
				expired: legacy || e.now.Sub(used) > projectCacheMaxAge,
				remove:  func(ctx context.Context) error { return removeCache(ctx, path) }})
		}
	}
	if e.docker == nil {
		return out
	}
	vols, err := e.docker.Volumes(ctx)
	if err != nil {
		return out
	}
	mountedVols := mountedVolumes(ctrs)
	for _, v := range vols {
		project, ok := isImageVolumeCache(v)
		if !ok || mountedVols[v.Name] {
			continue
		}
		used := projectUse[project]
		if used.IsZero() {
			used = v.Created
		}
		if e.now.Sub(used) < recentlyUsed {
			continue
		}
		name := v.Name
		out = append(out, tidyItem{what: "volume " + name, kind: tidyCaches, disk: e.dockerDisk, used: used,
			expired: e.now.Sub(used) > projectCacheMaxAge,
			remove:  func(ctx context.Context) error { return e.docker.RemoveVolume(ctx, name) }})
	}
	return out
}

// measure adds up, per disk, what the policy could remove: job checkouts and
// project caches in the cache dir, Takt's images and volumes, and VM images
// no longer needed. The registry, mirrors and a needed VM image stay
// whatever the policy does, so they don't count against maxTaktPercent.
func (e *tidyEnv) measure(ctx context.Context) {
	if e.cacheDisk != nil {
		e.cacheDisk.takt += dirBytes(filepath.Join(e.root, "cache")) + dirBytes(filepath.Join(e.root, "worktrees"))
	}
	if e.docker != nil && e.dockerDisk != nil {
		e.dockerDisk.takt += e.docker.TaktBytes(ctx)
	}
	if e.vmImages != nil {
		for _, it := range e.vmImages(e, ctx) {
			if it.disk != nil {
				it.disk.takt += it.bytes
			}
		}
	}
}

// tidyDisks runs one pass over this machine (and whatever tidyElsewhere
// covers, a Mac's Linux VM), one at a time across processes.
func tidyDisks(ctx context.Context, log io.Writer, measure bool) tidyReport {
	root := cacheRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return tidyReport{}
	}
	unlock := lockFile(filepath.Join(root, ".evict.lock"))
	defer unlock()
	rep := runTidy(ctx, newTidyEnv(ctx, root, measure).steps(), log)
	rep.merge(tidyElsewhere(ctx, log))
	return rep
}

// keepDisksTidy runs a pass every DiskTidyEvery, the first a few minutes
// after the worker starts.
func keepDisksTidy(ctx context.Context) {
	wait := 5 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = DiskTidyEvery
		pctx, cancel := context.WithTimeout(ctx, 50*time.Minute)
		rep := tidyDisks(pctx, os.Stderr, true)
		cancel()
		reportTidy(ctx, tidyMachineName(), rep)
	}
}

// tidyBeforeJob runs a pass before a job builds or starts when a disk it
// writes to has less than keepFreePercent free.
func tidyBeforeJob(out io.Writer) {
	root := cacheRoot()
	_ = os.MkdirAll(root, 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	short := false
	if free, size, _, ok := statDisk(root); ok && free*100 < size*keepFreePercent {
		short = true
	}
	if !short && !dockerDiskShort(ctx) {
		return
	}
	rep := tidyDisks(ctx, out, false)
	reportTidy(ctx, tidyMachineName(), rep)
}

// runTidyDiskCLI is `takt worker tidy-disk [--vm]`: one pass, then what it
// freed and Docker's disk as JSON on stdout. A Mac runs it in its Linux VM
// and a Windows machine in its WSL distro, with --vm: everything in that
// VM's Docker is Takt's.
func runTidyDiskCLI(args []string) int {
	for _, a := range args {
		if a == "--vm" {
			ownedVM = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	rep := tidyDisks(ctx, os.Stderr, true)
	rep.DiskFree, rep.DiskSize, _ = dockerDiskSpace(ctx)
	if rep.total() > 0 && runtime.GOOS == "linux" {
		// Hand freed blocks back to the disk image (the Mac's, in its VM).
		_ = exec.CommandContext(ctx, "sudo", "-n", "fstrim", "-a").Run()
	}
	b, _ := json.Marshal(rep)
	fmt.Println(string(b))
	return 0
}
