//go:build !windows

package worker

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/filelock"
)

// Trimming a project's cargo target dir (cargoTarget). Cargo writes each
// unit it builds (a crate, or a build script or its run, in one profile and
// configuration) into the target dir and never removes one: every
// dependency upgrade, feature set and profile leaves another, so the dir of
// a project built every day grows by tens of GB a week, and the age rule
// that removes a whole cache never applies to it.
//
// Every pass removes whole units, least recently used first, until the dir
// is under cargoTargetCap. A unit is, in cargo's long-standing layout, its
// fingerprint dir <profile>/.fingerprint/<name>-<hash> and everything named
// <name>-<hash> in <profile>/deps, build and examples; in cargo's newer
// layout, the dir <profile>/build/<package>/<hash>, its fingerprint inside.
// The fingerprint goes first: cargo rebuilds a unit that has none, and a
// pass cut short leaves only outputs without one, which the next pass
// removes as leftovers. Incremental sessions (<profile>/incremental/<crate>-<hash>)
// go on their own: without its session, rustc compiles a crate whole once.
//
// A unit's last use: cargo writes a unit's fingerprint when it builds it
// and nothing when it finds it fresh, and the cache disk is often mounted
// noatime, so reading leaves no trace either. But each fingerprint names
// the fingerprints of the units it was built against, and a build used all
// of them. So a unit's last use is the newest of its own build and the last
// use of every unit built against it. Units from old dependency versions,
// profiles and feature sets that nothing builds against any more go first;
// a dependency never goes before what was built against it (cargo would
// rebuild that anyway); and nothing a build used in the last recentlyUsed
// goes, even when that leaves the dir over its cap. A unit a job only found
// fresh counts from its last build.
//
// Never while a job uses the dir: each job holds its lock shared from
// before it mounts the dir until its container is gone (prepareCargoTarget),
// and a pass trims only when it can take the lock exclusively and no
// container that is running, or created to run, mounts the dir.

// cargoTargetCap is how much one cargo target dir may take on a disk of
// diskSize bytes (0 when unknown).
func cargoTargetCap(diskSize uint64) uint64 {
	limit := uint64(cargoTargetMax)
	if part := diskSize / 100 * cargoTargetMaxPercent; diskSize > 0 && part < limit {
		limit = part
	}
	return limit
}

var (
	// A unit's files are named <name>-<hash>, then an extension or none.
	cargoHashRe = regexp.MustCompile(`-([0-9a-f]{16})(\.|$)`)
	cargoHexRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	// rustc's temporary dirs, left in deps by a compile that was killed.
	rustcTempRe = regexp.MustCompile(`^(rustc|rmeta)[A-Za-z0-9]{6}$`)
)

// removeCargoPaths removes paths under a target dir; tests fake it.
var removeCargoPaths = removeUnder

// cargoUnit is what a trim removes at once: a unit, an incremental
// session, or a leftover.
type cargoUnit struct {
	// paths, relative to the target dir: the fingerprint dir first when
	// the unit has one.
	paths       []string
	fingerprint bool
	pkgDir      string    // the newer layout's build/<package>, removed once empty
	built       time.Time // its newest file
	used        time.Time // its last use (settleCargoUse)
	// rank: how many dependency steps it is from a unit nothing is built
	// against. Among equally recent units, dependents go first.
	rank    int
	hashes  []string // its fingerprint hashes, as cargo writes them
	deps    []string // the fingerprint hashes of the units it was built against
	parents []*cargoUnit
	bytes   uint64
}

// cargoProfiles finds the profile dirs in a target dir: debug, release,
// <triple>/debug, and those of a target dir nested in it (a job that set
// CARGO_TARGET_DIR under it). Cargo keeps a lock file in each.
func cargoProfiles(target string) []string {
	var out []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, en := range entries {
			if !en.IsDir() && (en.Name() == ".cargo-lock" || en.Name() == ".cargo-build-lock") {
				out = append(out, dir)
				return
			}
		}
		if depth == 4 {
			return
		}
		for _, en := range entries {
			if en.IsDir() {
				walk(filepath.Join(dir, en.Name()), depth+1)
			}
		}
	}
	walk(target, 0)
	return out
}

func modTime(path string) time.Time {
	if info, err := os.Lstat(path); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

// readFingerprint reads a unit's fingerprint dir: when cargo last wrote it,
// the unit's hashes (a file X holding one, beside its X.json) and the
// hashes of the units it was built against (X.json's deps, each ending in
// the dependency's hash as a number).
func (u *cargoUnit) readFingerprint(dir string) {
	entries, _ := os.ReadDir(dir)
	have := map[string]bool{}
	for _, en := range entries {
		have[en.Name()] = true
		if info, err := en.Info(); err == nil {
			u.built = latest(u.built, info.ModTime())
		}
	}
	for _, en := range entries {
		name := en.Name()
		if have[name+".json"] {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				if h := strings.TrimSpace(string(b)); cargoHexRe.MatchString(h) {
					u.hashes = append(u.hashes, h)
				}
			}
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var fp struct {
			Deps [][]json.RawMessage `json:"deps"`
		}
		if json.Unmarshal(b, &fp) != nil {
			continue
		}
		for _, d := range fp.Deps {
			if len(d) == 0 {
				continue
			}
			if n, err := strconv.ParseUint(string(d[len(d)-1]), 10, 64); err == nil {
				var le [8]byte
				binary.LittleEndian.PutUint64(le[:], n)
				u.deps = append(u.deps, hex.EncodeToString(le[:]))
			}
		}
	}
}

// cargoUnits lists the units, incremental sessions and leftovers of one
// profile dir, with paths relative to target.
func cargoUnits(target, profile string) []*cargoUnit {
	rel := func(p string) string {
		r, _ := filepath.Rel(target, p)
		return r
	}
	var units []*cargoUnit
	leftover := func(p string) {
		units = append(units, &cargoUnit{paths: []string{rel(p)}, built: modTime(p)})
	}
	byHash := map[string]*cargoUnit{}
	fps, _ := os.ReadDir(filepath.Join(profile, ".fingerprint"))
	for _, en := range fps {
		m := cargoHashRe.FindStringSubmatch(en.Name())
		if m == nil || !en.IsDir() {
			continue
		}
		dir := filepath.Join(profile, ".fingerprint", en.Name())
		u := &cargoUnit{fingerprint: true, paths: []string{rel(dir)}}
		u.readFingerprint(dir)
		byHash[m[1]] = u
		units = append(units, u)
	}
	for _, sub := range []string{"deps", "examples", "build"} {
		dir := filepath.Join(profile, sub)
		entries, _ := os.ReadDir(dir)
		for _, en := range entries {
			p := filepath.Join(dir, en.Name())
			if m := cargoHashRe.FindStringSubmatch(en.Name()); m != nil {
				if u := byHash[m[1]]; u != nil {
					u.paths = append(u.paths, rel(p))
				} else {
					leftover(p)
				}
				continue
			}
			if sub == "deps" && rustcTempRe.MatchString(en.Name()) {
				leftover(p)
				continue
			}
			if sub != "build" || !en.IsDir() {
				continue
			}
			// The newer layout: build/<package>/<hash>/, its fingerprint inside.
			hashes, _ := os.ReadDir(p)
			for _, h := range hashes {
				if !h.IsDir() || !cargoHexRe.MatchString(h.Name()) {
					continue
				}
				up := filepath.Join(p, h.Name())
				fp := filepath.Join(up, "fingerprint")
				if info, err := os.Stat(fp); err != nil || !info.IsDir() {
					leftover(up)
					units[len(units)-1].pkgDir = rel(p)
					continue
				}
				u := &cargoUnit{fingerprint: true, paths: []string{rel(fp), rel(up)}, pkgDir: rel(p)}
				u.readFingerprint(fp)
				units = append(units, u)
			}
		}
	}
	incDir := filepath.Join(profile, "incremental")
	sessions, _ := os.ReadDir(incDir)
	for _, en := range sessions {
		p := filepath.Join(incDir, en.Name())
		u := &cargoUnit{paths: []string{rel(p)}, built: modTime(p)}
		if en.IsDir() {
			inside, _ := os.ReadDir(p)
			for _, s := range inside {
				if info, err := s.Info(); err == nil {
					u.built = latest(u.built, info.ModTime())
				}
			}
		}
		units = append(units, u)
	}
	return units
}

// settleCargoUse gives each unit its last use: the newest of its own build
// and the last use of every unit built against it.
func settleCargoUse(units []*cargoUnit) {
	byHash := map[string]*cargoUnit{}
	for _, u := range units {
		for _, h := range u.hashes {
			byHash[h] = u
		}
	}
	for _, u := range units {
		for _, d := range u.deps {
			if dep := byHash[d]; dep != nil && dep != u {
				dep.parents = append(dep.parents, u)
			}
		}
	}
	const visiting, done = 1, 2
	state := map[*cargoUnit]int{}
	var settle func(u *cargoUnit)
	settle = func(u *cargoUnit) {
		if state[u] != 0 {
			return // settled, or a cycle, which cargo's graph doesn't have
		}
		state[u] = visiting
		u.used = u.built
		for _, p := range u.parents {
			settle(p)
			u.used = latest(u.used, p.used)
			u.rank = max(u.rank, p.rank+1)
		}
		state[u] = done
	}
	for _, u := range units {
		settle(u)
	}
}

// cargoTrimPlan picks the units to remove, least recently used first, until
// what is left of total fits in limit, but none used since keepAfter.
// size gives a unit's size; only the units it picks are measured.
func cargoTrimPlan(units []*cargoUnit, total, limit uint64, keepAfter time.Time, size func(*cargoUnit) uint64) []*cargoUnit {
	sort.SliceStable(units, func(i, j int) bool {
		if !units[i].used.Equal(units[j].used) {
			return units[i].used.Before(units[j].used)
		}
		return units[i].rank < units[j].rank
	})
	var out []*cargoUnit
	for _, u := range units {
		if total <= limit || !u.used.Before(keepAfter) {
			break
		}
		u.bytes = size(u)
		total -= min(u.bytes, total)
		out = append(out, u)
	}
	return out
}

// cargoBytes is the disk space the files under path take, each shared
// among its hard links (cargo hard-links what it builds to its final name).
func cargoBytes(path string) uint64 {
	var total uint64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				total += uint64(st.Blocks) * 512 / max(uint64(st.Nlink), 1)
			}
		}
		return nil
	})
	return total
}

// trimCargoTarget removes a target dir's least recently used units until
// it fits in limit, never one used since keepAfter, and says how much it
// freed and how many it removed. The caller holds the dir's lock.
func trimCargoTarget(ctx context.Context, target string, limit uint64, keepAfter time.Time) (freed uint64, removed int, err error) {
	total := uint64(math.MaxUint64) // a limit of 0: whatever it takes
	if limit > 0 {
		if total = cargoBytes(target); total <= limit {
			return 0, 0, nil
		}
	}
	var units []*cargoUnit
	for _, p := range cargoProfiles(target) {
		units = append(units, cargoUnits(target, p)...)
	}
	settleCargoUse(units)
	plan := cargoTrimPlan(units, total, limit, keepAfter, func(u *cargoUnit) uint64 {
		var n uint64
		for i, p := range u.paths {
			if i == 0 && u.fingerprint && len(u.paths) > 1 && strings.HasPrefix(p, u.paths[1]+string(filepath.Separator)) {
				continue // inside the unit's dir, counted with it
			}
			n += cargoBytes(filepath.Join(target, p))
		}
		return n
	})
	if len(plan) == 0 {
		return 0, 0, nil
	}
	exists := func(rel string) bool {
		_, err := os.Lstat(filepath.Join(target, rel))
		return err == nil
	}
	// Fingerprints first: a unit's outputs go only once cargo can't take
	// them for fresh.
	var fps []string
	for _, u := range plan {
		if u.fingerprint {
			fps = append(fps, u.paths[0])
		}
	}
	err = removeCargoPaths(ctx, target, fps)
	var rest []string
	var gone []*cargoUnit
	for _, u := range plan {
		if u.fingerprint && exists(u.paths[0]) {
			continue
		}
		gone = append(gone, u)
		for i, p := range u.paths {
			if i > 0 || !u.fingerprint {
				rest = append(rest, p)
			}
		}
	}
	if e := removeCargoPaths(ctx, target, rest); e != nil && err == nil {
		err = e
	}
	for _, u := range gone {
		left := false
		for _, p := range u.paths {
			left = left || exists(p)
		}
		if left {
			continue
		}
		freed += u.bytes
		removed++
		if u.pkgDir != "" {
			_ = os.Remove(filepath.Join(target, u.pkgDir)) // only once empty
		}
	}
	return freed, removed, err
}

// cargoTrimItems: each project's cargo target dir, trimmed to
// cargoTargetCap on every pass whatever the free space. Under pressure its
// build artifacts go by age too, one item per pressureAges step, in the
// pass's least-recently-used order with everything else. One unused for
// projectCacheMaxAge is left to cacheItems, which removes it whole.
func (e *tidyEnv) cargoTrimItems(context.Context) []tidyItem {
	var size uint64
	if e.cacheDisk != nil {
		size = e.cacheDisk.size
	}
	limit := cargoTargetCap(size)
	var out []tidyItem
	projects, _ := os.ReadDir(filepath.Join(e.root, "cache"))
	for _, p := range projects {
		dir := filepath.Join(e.root, "cache", p.Name())
		target := filepath.Join(dir, cargoTarget)
		info, err := os.Stat(target)
		if !p.IsDir() || err != nil || !info.IsDir() || e.now.Sub(info.ModTime()) > projectCacheMaxAge {
			continue
		}
		out = append(out, tidyItem{what: target + " (to its cap)", kind: tidyCargo, disk: e.cacheDisk, used: info.ModTime(), expired: true,
			trim: e.cargoTrim(dir, limit, recentlyUsed, "to keep it under "+formatGB(limit))})
		for _, age := range pressureAges {
			out = append(out, tidyItem{what: target + " (build artifacts unused for " + fmtAge(age) + ")", kind: tidyCargo, disk: e.cacheDisk, used: e.now.Add(-age),
				trim: e.cargoTrim(dir, 0, age, "unused for "+fmtAge(age)+", to free space on "+diskName(e.cacheDisk))})
		}
	}
	return out
}

func diskName(d *tidyDisk) string {
	if d == nil {
		return "its disk"
	}
	return d.name
}

// cargoTrim trims the cargo target dir in a project's cache dir to limit,
// removing no build artifact used within keep; why ends its log line.
// Never while a job uses the dir.
func (e *tidyEnv) cargoTrim(dir string, limit uint64, keep time.Duration, why string) func(context.Context) (uint64, string, error) {
	target := filepath.Join(dir, cargoTarget)
	return func(ctx context.Context) (uint64, string, error) {
		unlock, ok := filelock.TryLock(cargoTargetLock(dir))
		if !ok {
			return 0, "", errInUse
		}
		defer unlock()
		if e.mountedByJob(ctx, target) {
			return 0, "", errInUse
		}
		freed, n, err := trimCargoTarget(ctx, target, limit, e.now.Add(-keep))
		if n == 0 {
			return freed, "", err
		}
		what := "build artifacts"
		if n == 1 {
			what = "build artifact"
		}
		return freed, fmt.Sprintf("trimmed %s from %s: %d least recently used %s (%s)", formatGB(freed), target, n, what, why), err
	}
}

// mountedByJob says whether a container that runs, or was created to run,
// mounts path or anything under it; true when Docker can't tell.
func (e *tidyEnv) mountedByJob(ctx context.Context, path string) bool {
	if e.docker == nil {
		return false
	}
	ctrs, err := e.docker.Containers(ctx)
	if err != nil {
		return true
	}
	mounted := map[string]bool{}
	for _, c := range ctrs {
		if c.running() || c.State == "created" {
			for _, b := range c.Binds {
				mounted[b] = true
			}
		}
	}
	return inUse(path, mounted)
}

// formatGB writes a size for the log: "3.2 GB".
func formatGB(n uint64) string {
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}
