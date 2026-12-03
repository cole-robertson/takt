package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// Takt's disk policy. Everything Takt keeps on a worker (job checkouts,
// project images, containers and volumes, per-project caches, VM images)
// can be rebuilt, and nothing else would ever remove it, so the
// worker tidies it itself: every hour, and before a job when its disks are
// short of space.
//
// Each pass goes through the steps below, most expendable first. Anything
// past its age rule, and anything orphaned, goes on every pass whatever the
// free space. When a disk is under pressure (less than keepFreePercent of
// it free, or Takt's own files over maxTaktPercent of it), the pass also
// evicts what is still within its age, least recently used first, and
// stops as soon as the disk is back within budget. Nothing a running job
// uses, nothing used in the last recentlyUsed, and nothing that isn't
// Takt's is ever touched, with one exception: Docker's build cache, which
// Takt's builds share with everyone else's on the machine. Only when a disk
// is nearly full (lastResortFreePercent) after all of Takt's own steps does
// the pass prune build cache unused for buildCacheMaxAge, and the event
// says so.

// The rules, in one place.
const (
	// maxTaktPercent: what the policy may remove (project caches, Takt's
	// images and volumes, VM images no longer needed) may take at most this
	// much of a disk before older ones go. What it can't remove (the
	// registry, mirrors, checkouts, a needed VM image) doesn't count, so a
	// small disk never loses every cache trying to get under it.
	maxTaktPercent = 25
	// lastResortFreePercent: with less than this free after Takt's own
	// steps, the pass prunes Docker's shared build cache too.
	lastResortFreePercent = 5
	// DiskTidyEvery is how often the worker tidies on its own (and the
	// coordinator collects its registry's garbage).
	DiskTidyEvery = time.Hour
	// buildCacheMaxAge: the last resort prunes Docker build cache unused
	// this long, never newer.
	buildCacheMaxAge = 7 * 24 * time.Hour
	// imageMaxAge: a Takt image unused this long goes, except each
	// project's newest, which stays until a newer one replaces it.
	imageMaxAge = 7 * 24 * time.Hour
	// projectCacheMaxAge: a project's build and package caches (directories
	// in the cache dir, and the volumes its image declares) unused this long go.
	projectCacheMaxAge = 14 * 24 * time.Hour
	// cargoTargetMax: a project's cargo target dir may take this much, or
	// cargoTargetMaxPercent of its disk when that is less. Past it, every
	// pass removes its least recently used build artifacts, never any a
	// build used in the last recentlyUsed.
	cargoTargetMax        = 30 << 30
	cargoTargetMaxPercent = 10
	// cargoTargetLockName is the lock file beside a project's cargo target
	// dir: jobs hold it shared, a trim exclusively.
	cargoTargetLockName = ".cargo-target.lock"
	// vmImageMaxAge: a VM image this machine's settings no longer need
	// (an old Tart image, the Windows image once Windows VMs are off) goes
	// after this long unused. Images the settings need always stay.
	vmImageMaxAge = 30 * 24 * time.Hour
	// checkoutMaxAge: a job's checkout goes this long after the job ended
	// (its artifacts went back as it ended).
	checkoutMaxAge = 24 * time.Hour
	// mirrorMaxAge: a repository's mirror that took no snapshot and no
	// checkout this long goes (only by age: rebuilding one ships the
	// repository's whole history again).
	mirrorMaxAge = 14 * 24 * time.Hour
	// jobRecordMaxAge: an attempt's runtime directory (its log and result,
	// which a coordinator restarted meanwhile reads) goes this long after
	// the job ended.
	jobRecordMaxAge = 7 * 24 * time.Hour
	// orphanGrace: a stopped Takt container, or one created but never
	// started, is an orphan after this long (a job starting has one briefly).
	orphanGrace = time.Hour
	// recentlyUsed protects anything used this recently, even under
	// pressure: a job that is starting may be about to use it.
	recentlyUsed = 3 * time.Hour
	// reportFreedOver: a pass that frees more than this tells the
	// coordinator, which shows it in the dashboard's event log.
	reportFreedOver = 5 << 30
)

// keepFreePercent is how much of each disk Takt writes to stays free; tests
// change it.
var keepFreePercent = uint64(paths.KeepFreePercent)

// What a pass freed, by kind, in the order the event names them.
const (
	tidyBuildCache = "build cache"
	// tidyVMBuildCache is the build cache in a VM Takt owns: all Takt's,
	// so it goes by the rules like any of Takt's own things.
	tidyVMBuildCache = "build caches"
	tidyImages       = "images"
	tidyOrphans      = "leftover containers and volumes"
	tidyCaches       = "project caches"
	tidyCargo        = "cargo build artifacts"
	tidyVMImages     = "VM images"
	tidyCheckouts    = "job checkouts"
	tidyMirrors      = "repository mirrors"
)

var tidyKinds = []string{tidyBuildCache, tidyVMBuildCache, tidyCheckouts, tidyMirrors, tidyImages, tidyOrphans, tidyCargo, tidyCaches, tidyVMImages}

// tidyDisk is one disk Takt writes to: its free space and size, and how
// much of it Takt's own files take (0 when not measured).
type tidyDisk struct {
	name             string
	free, size, takt uint64
	stat             func() (free, size uint64, ok bool)
}

func (d *tidyDisk) refresh() {
	if d == nil || d.stat == nil {
		return
	}
	if free, size, ok := d.stat(); ok {
		d.free, d.size = free, size
	}
}

// short says whether the disk has less than keepFreePercent free.
func (d *tidyDisk) short() bool { return d.below(keepFreePercent) }

// below says whether the disk has less than pct percent free.
func (d *tidyDisk) below(pct uint64) bool {
	return d != nil && d.size > 0 && d.free*100 < d.size*pct
}

// over says whether the disk is under pressure: short of free space, or
// with Takt's own files over their share of it.
func (d *tidyDisk) over() bool {
	return d.short() || (d != nil && d.size > 0 && d.takt*100 > d.size*maxTaktPercent)
}

// tidyItem is one thing a pass may remove.
type tidyItem struct {
	what    string    // for the log: "takt/app:3f2a", "~/.cache/takt/cache/app/cargo-target"
	kind    string    // one of tidyKinds
	disk    *tidyDisk // the disk removing it frees
	used    time.Time // its last use: under pressure the oldest go first
	expired bool      // past its age rule, or orphaned: it goes on every pass
	// lastResort: it goes only when its disk has less than
	// lastResortFreePercent free (it isn't only Takt's).
	lastResort bool
	bytes      uint64 // its size when known, else 0
	remove     func(context.Context) error
	// trim, when set, takes the place of remove: it removes part of the
	// item on every pass, and says what it freed and the line for the log
	// ("" when it had nothing to do).
	trim func(context.Context) (freed uint64, line string, err error)
}

// tidyStep lists a step's items when the pass reaches it, so it sees what
// the steps before it removed.
type tidyStep struct {
	name string
	list func(context.Context) []tidyItem
}

// tidyReport is what a pass freed, by kind.
type tidyReport struct {
	Freed map[string]uint64 `json:"freed"`
	// DiskFree and DiskSize are Docker's disk after the pass, which a VM's
	// pass reports to its host (takt worker tidy-disk --vm).
	DiskFree uint64 `json:"disk_free,omitempty"`
	DiskSize uint64 `json:"disk_size,omitempty"`
}

func (r *tidyReport) add(kind string, n uint64) {
	if r.Freed == nil {
		r.Freed = map[string]uint64{}
	}
	r.Freed[kind] += n
}

func (r tidyReport) total() uint64 {
	var t uint64
	for _, n := range r.Freed {
		t += n
	}
	return t
}

func (r *tidyReport) merge(o tidyReport) {
	for k, n := range o.Freed {
		r.add(k, n)
	}
}

// message is the event's text: "freed 38 GB on flow: old images and
// project caches", and the last resort when it ran.
func (r tidyReport) message(machine string) string {
	var kinds []string
	for _, k := range tidyKinds {
		if r.Freed[k] > 0 && k != tidyBuildCache {
			kinds = append(kinds, k)
		}
	}
	what := ""
	switch len(kinds) {
	case 0:
	case 1:
		what = kinds[0]
	default:
		what = strings.Join(kinds[:len(kinds)-1], ", ") + " and " + kinds[len(kinds)-1]
	}
	gb := (r.total() + 1<<29) >> 30
	msg := fmt.Sprintf("freed %d GB on %s: ", gb, machine)
	if what != "" {
		msg += "old " + what
	}
	if r.prunedShared() {
		if what != "" {
			msg += "; "
		}
		msg += "pruned Docker's shared build cache older than 7 days"
	}
	return msg
}

// prunedShared says whether the last resort pruned Docker's build cache.
func (r tidyReport) prunedShared() bool {
	_, ran := r.Freed[tidyBuildCache]
	return ran
}

// runTidy runs the steps in order. Expired items always go; the others go
// only while their disk is under pressure, least recently used first, so
// the pass stops evicting once the disk is back within budget.
func runTidy(ctx context.Context, steps []tidyStep, log io.Writer) tidyReport {
	var rep tidyReport
	for _, st := range steps {
		items := st.list(ctx)
		sort.SliceStable(items, func(i, j int) bool { return items[i].used.Before(items[j].used) })
		for _, it := range items {
			if ctx.Err() != nil {
				return rep
			}
			if it.trim != nil {
				freed, line, err := it.trim(ctx)
				if err != nil {
					fmt.Fprintf(log, "takt: could not trim %s: %s\n", it.what, lastLines(err.Error(), 1))
				}
				if line != "" {
					fmt.Fprintf(log, "takt: %s\n", line)
				}
				if it.disk != nil {
					it.disk.refresh()
					it.disk.takt -= min(freed, it.disk.takt)
				}
				if freed > 0 {
					rep.add(it.kind, freed)
				}
				continue
			}
			if it.lastResort {
				if it.disk.refresh(); !it.disk.below(lastResortFreePercent) {
					continue
				}
			} else if !it.expired && !it.disk.over() {
				continue
			}
			it.disk.refresh()
			var before uint64
			if it.disk != nil {
				before = it.disk.free
			}
			if err := it.remove(ctx); err != nil {
				fmt.Fprintf(log, "takt: could not remove %s: %s\n", it.what, lastLines(err.Error(), 1))
				continue
			}
			it.disk.refresh()
			freed := it.bytes
			if it.disk != nil && it.disk.free > before && it.disk.free-before > freed {
				freed = it.disk.free - before
			}
			if it.disk != nil {
				it.disk.takt -= min(freed, it.disk.takt)
			}
			rep.add(it.kind, freed)
			why := "unused for long"
			if it.lastResort {
				why = fmt.Sprintf("less than %d%% of %s free", lastResortFreePercent, it.disk.name)
			} else if !it.expired {
				why = "to free space on " + it.disk.name
			}
			if it.used.IsZero() {
				fmt.Fprintf(log, "takt: removed %s (%s)\n", it.what, why)
			} else {
				fmt.Fprintf(log, "takt: removed %s (last used %s, %s)\n", it.what, it.used.Format("Jan 2 15:04"), why)
			}
		}
	}
	return rep
}

// reportTidy tells the coordinator when a pass freed a lot.
func reportTidy(ctx context.Context, machine string, rep tidyReport) {
	// Pruning the build cache everyone shares is always worth a line.
	if (rep.total() <= reportFreedOver && !rep.prunedShared()) || ReportEvent == nil {
		return
	}
	_ = ReportEvent(ctx, "disk", rep.message(machine))
}

// markUsed records that a job used something now, in a marker file: Docker
// keeps no last use of images, and atime is often off.
func markUsed(path string) {
	now := time.Now()
	if err := os.Chtimes(path, now, now); err == nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if f, err := os.Create(path); err == nil {
		_ = f.Close()
	}
}

// lastUsed is when markUsed last marked path, or the zero time.
func lastUsed(path string) time.Time {
	if info, err := os.Stat(path); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// tidyMachineName names this machine in the event.
func tidyMachineName() string {
	if cfg, err := loadLinkConfig(); err == nil && cfg.Name != "" {
		return cfg.Name
	}
	h, _ := os.Hostname()
	return strings.Split(h, ".")[0]
}
