//go:build !windows

package worker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/filelock"
)

// cargoTree builds a fake cargo target dir: units in a profile, in cargo's
// long-standing layout or its newer one, with real fingerprints.
type cargoTree struct {
	t      *testing.T
	target string
	now    time.Time
}

func newCargoTree(t *testing.T, target string, profiles ...string) *cargoTree {
	for _, p := range profiles {
		if err := os.MkdirAll(filepath.Join(target, p), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(target, p, ".cargo-lock"), nil, 0o644)
	}
	return &cargoTree{t: t, target: target, now: time.Now()}
}

func fpHex(n uint64) string {
	var le [8]byte
	binary.LittleEndian.PutUint64(le[:], n)
	return hex.EncodeToString(le[:])
}

func (c *cargoTree) write(rel string, size int, age time.Duration) {
	p := filepath.Join(c.target, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(p, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		c.t.Fatal(err)
	}
	at := c.now.Add(-age)
	// The file and the folders it made, as if all were written then.
	for q := p; q != c.target && strings.HasPrefix(q, c.target); q = filepath.Dir(q) {
		_ = os.Chtimes(q, at, at)
	}
}

// fingerprint writes a unit's fingerprint files into dir: its hash fp,
// the hashes of the units it was built against, built age ago.
func (c *cargoTree) fingerprint(dir, name string, fp uint64, deps []uint64, age time.Duration) {
	var ds []string
	for i, d := range deps {
		ds = append(ds, fmt.Sprintf(`[%d,"dep%d",false,%d]`, 1000+i, i, d))
	}
	c.write(filepath.Join(dir, "lib-"+name), 0, age)
	_ = os.WriteFile(filepath.Join(c.target, dir, "lib-"+name), []byte(fpHex(fp)), 0o644)
	c.write(filepath.Join(dir, "lib-"+name+".json"), 0, age)
	_ = os.WriteFile(filepath.Join(c.target, dir, "lib-"+name+".json"),
		[]byte(`{"rustc":1,"deps":[`+strings.Join(ds, ",")+`],"local":[]}`), 0o644)
	for _, f := range []string{"lib-" + name, "lib-" + name + ".json"} {
		at := c.now.Add(-age)
		_ = os.Chtimes(filepath.Join(c.target, dir, f), at, at)
	}
}

// oldUnit is a unit in <profile>/.fingerprint, deps and build; it gives
// back its paths.
func (c *cargoTree) oldUnit(profile, name, hash string, fp uint64, deps []uint64, size int, age time.Duration) []string {
	fpDir := filepath.Join(profile, ".fingerprint", name+"-"+hash)
	c.fingerprint(fpDir, name, fp, deps, age)
	rlib := filepath.Join(profile, "deps", "lib"+name+"-"+hash+".rlib")
	dep := filepath.Join(profile, "deps", name+"-"+hash+".d")
	out := filepath.Join(profile, "build", name+"-"+hash, "out", "gen.rs")
	c.write(rlib, size, age)
	c.write(dep, 10, age)
	c.write(out, 10, age)
	return []string{fpDir, rlib, dep, filepath.Join(profile, "build", name+"-"+hash)}
}

// newUnit is a unit in cargo's newer layout: <profile>/build/<pkg>/<hash>.
func (c *cargoTree) newUnit(profile, name, hash string, fp uint64, deps []uint64, size int, age time.Duration) string {
	dir := filepath.Join(profile, "build", name, hash)
	c.fingerprint(filepath.Join(dir, "fingerprint"), name, fp, deps, age)
	c.write(filepath.Join(dir, "out", "lib"+name+"-"+hash+".rlib"), size, age)
	return dir
}

func (c *cargoTree) exists(rel string) bool {
	_, err := os.Lstat(filepath.Join(c.target, rel))
	return err == nil
}

const mb = 1 << 20

// A busy project's target dir grew past 100 GB: a trim removes what
// nothing builds against any more, least recently used first, keeps every
// dependency of a recent build however long ago it was built, and keeps
// everything used recently even over the cap.
func TestCargoTrimRemovesTheLeastRecentlyUsedUnits(t *testing.T) {
	c := newCargoTree(t, t.TempDir(), "debug", "release")
	day := 24 * time.Hour
	// serde, built 20 days ago and found fresh since, is a dependency of
	// app, built a day ago; old-serde is the version before an upgrade.
	serde := c.oldUnit("debug", "serde", "1111111111111111", 101, nil, mb, 20*day)
	oldSerde := c.oldUnit("debug", "serde", "2222222222222222", 102, nil, mb, 10*day)
	app := c.oldUnit("debug", "app", "3333333333333333", 103, []uint64{101}, mb, day)
	// An incremental session from 5 days ago, a release build from 2 days
	// ago in the newer layout, a temp dir of a killed rustc.
	c.write("debug/incremental/app-0abc/s-old/query-cache.bin", mb, 5*day)
	release := c.newUnit("release", "app", "4444444444444444", 104, nil, mb, 2*day)
	c.write("debug/deps/rustcAbC123/lib.o", mb, 30*day)
	ctx := context.Background()

	total := cargoBytes(c.target)
	freed, n, err := trimCargoTarget(ctx, c.target, total-2*mb-mb/2, c.now.Add(-3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// Oldest first: the temp dir (30 days), old serde (10), the
	// incremental session (5). Serde counts from app's build.
	if n != 3 || freed < 3*mb {
		t.Fatalf("removed %d units, %d bytes", n, freed)
	}
	for _, p := range append(oldSerde, "debug/incremental/app-0abc", "debug/deps/rustcAbC123") {
		if c.exists(p) {
			t.Errorf("%s left", p)
		}
	}
	for _, p := range append(append(append([]string{}, serde...), app...), release) {
		if !c.exists(p) {
			t.Errorf("%s removed", p)
		}
	}

	// Under a cap of nothing, everything but what was used in the last 36
	// hours goes, the release build's package dir with it.
	if _, _, err := trimCargoTarget(ctx, c.target, 0, c.now.Add(-36*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if c.exists(release) || c.exists("release/build/app") {
		t.Error("the release build, last used 2 days ago, was kept")
	}
	for _, p := range append(append([]string{}, serde...), app...) {
		if !c.exists(p) {
			t.Errorf("%s, used a day ago, removed", p)
		}
	}
	if !c.exists("debug/.cargo-lock") {
		t.Error("removed cargo's lock")
	}
}

// Last use runs down the dependency graph, across profiles (a build for
// another target builds its build scripts in the host's), and among units
// equally recent the one built against the other goes first.
func TestCargoUseFollowsWhatWasBuiltAgainstIt(t *testing.T) {
	c := newCargoTree(t, t.TempDir(), "debug", "x86_64-pc-windows-msvc/debug")
	day := 24 * time.Hour
	c.oldUnit("debug", "cc", "1111111111111111", 201, nil, 0, 30*day)
	c.oldUnit("debug", "zstd-sys", "2222222222222222", 202, []uint64{201}, 0, 20*day)
	c.newUnit("x86_64-pc-windows-msvc/debug", "zstd", "3333333333333333", 203, []uint64{202}, 0, day)
	var units []*cargoUnit
	for _, p := range cargoProfiles(c.target) {
		units = append(units, cargoUnits(c.target, p)...)
	}
	settleCargoUse(units)
	if len(units) != 3 {
		t.Fatalf("%d units", len(units))
	}
	want := c.now.Add(-day)
	for _, u := range units {
		if d := u.used.Sub(want); d < -time.Second || d > time.Second {
			t.Errorf("%s last used %s, want %s", u.paths[0], u.used, want)
		}
	}
	plan := cargoTrimPlan(units, 3, 2, c.now, func(*cargoUnit) uint64 { return 1 })
	if len(plan) != 1 || !strings.Contains(plan[0].paths[0], "zstd/") {
		t.Fatalf("removed %v first, want what was built against the others", plan[0].paths)
	}
}

// Cargo writes a unit's hash as the hex of its little-endian bytes, and
// names its dependencies' hashes as numbers (from a real target dir).
func TestReadFingerprintMatchesCargo(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "lib-ahash"), []byte("d1cbdbeb96d52f8e"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "lib-ahash.json"), []byte(`{"rustc":2467252760697041086,"features":"[\"default\"]","target":8470944000320059508,"profile":2241668132362809309,"path":6899238605313040762,"deps":[[966925859616469517,"build_script_build",false,3691578019130782009]],"local":[{"CheckDepInfo":{"dep_info":"debug/.fingerprint/ahash-5e68b3bc5d01b190/dep-lib-ahash","checksum":false}}],"rustflags":[],"config":9396254390672932401,"compile_kind":0}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "dep-lib-ahash"), []byte("x"), 0o644)
	var u cargoUnit
	u.readFingerprint(dir)
	// 3931ee4aa61e3b33 is the hash file of ahash's build-script run.
	if !slices.Equal(u.hashes, []string{"d1cbdbeb96d52f8e"}) || !slices.Equal(u.deps, []string{"3931ee4aa61e3b33"}) {
		t.Fatalf("hashes %v, deps %v", u.hashes, u.deps)
	}
}

// A unit's outputs never go while its fingerprint stays: cargo would take
// them for fresh. Outputs left without a fingerprint (a pass cut short) go
// on the next pass.
func TestCargoTrimNeverLeavesAFingerprintWithoutItsOutputs(t *testing.T) {
	c := newCargoTree(t, t.TempDir(), "debug")
	day := 24 * time.Hour
	a := c.oldUnit("debug", "a", "1111111111111111", 1, nil, mb, 9*day)
	b := c.oldUnit("debug", "b", "2222222222222222", 2, nil, mb, 8*day)
	n := c.newUnit("debug", "n", "3333333333333333", 3, nil, mb, 7*day)
	real := removeCargoPaths
	t.Cleanup(func() { removeCargoPaths = real })
	// b's and n's fingerprints can't be removed (another user's files, and
	// no root container to help).
	removeCargoPaths = func(ctx context.Context, dir string, rels []string) error {
		var keep []string
		for _, r := range rels {
			if r != b[0] && r != filepath.Join(n, "fingerprint") {
				keep = append(keep, r)
			}
		}
		_ = real(ctx, dir, keep)
		if len(keep) < len(rels) {
			return errors.New("permission denied")
		}
		return nil
	}
	if _, removed, err := trimCargoTarget(context.Background(), c.target, 0, c.now); err == nil || removed != 1 {
		t.Fatalf("removed %d, error %v", removed, err)
	}
	for _, p := range a {
		if c.exists(p) {
			t.Errorf("%s left", p)
		}
	}
	for _, p := range append(append([]string{}, b...), n) {
		if !c.exists(p) {
			t.Errorf("%s removed while its fingerprint stays", p)
		}
	}

	// A pass cut short after b's fingerprint went: its outputs go next time.
	removeCargoPaths = real
	_ = os.RemoveAll(filepath.Join(c.target, b[0]))
	_ = os.RemoveAll(filepath.Join(c.target, n, "fingerprint"))
	// (Removing a fingerprint made its folder new: look an hour ahead.)
	if _, _, err := trimCargoTarget(context.Background(), c.target, 0, c.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(append([]string{}, b...), n) {
		if c.exists(p) {
			t.Errorf("leftover %s kept", p)
		}
	}
}

// The tidy pass trims each project's target dir to its cap whatever the
// free space, never while a job holds it or a container mounts it.
func TestTidyTrimsCargoTargetsNobodyUses(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cache", "app")
	target := filepath.Join(dir, cargoTarget)
	c := newCargoTree(t, target, "debug")
	day := 24 * time.Hour
	stale := c.oldUnit("debug", "old", "1111111111111111", 1, nil, 2*mb, 10*day)
	live := c.oldUnit("debug", "app", "2222222222222222", 2, nil, 2*mb, time.Hour)
	// A 30 MB disk with plenty free: the cap is 10% of it, 3 MB.
	docker := &fakeDocker{}
	e := &tidyEnv{now: time.Now(), root: root, docker: docker, cacheDisk: fakeDisk(25*mb, 30*mb, 0)}
	pass := func() string {
		var log bytes.Buffer
		runTidy(context.Background(), []tidyStep{{"cargo targets", e.cargoTrimItems}}, &log)
		return log.String()
	}

	release, err := filelock.LockShared(cargoTargetLock(dir))
	if err != nil {
		t.Fatal(err)
	}
	if log := pass(); log != "" || !c.exists(stale[0]) {
		t.Fatalf("trimmed while a job held the target: %q", log)
	}
	release()

	docker.containers = []dContainer{{ID: "c", State: "created", Binds: []string{target}}}
	if log := pass(); log != "" || !c.exists(stale[0]) {
		t.Fatalf("trimmed while a container mounts the target: %q", log)
	}
	docker.containers = []dContainer{{ID: "c", State: "exited", Binds: []string{target}}}

	log := pass()
	if !strings.HasPrefix(log, "takt: trimmed ") || !strings.Contains(log, " from "+target+": 1 least recently used build artifact (to keep it under ") {
		t.Fatalf("log %q", log)
	}
	for _, p := range stale {
		if c.exists(p) {
			t.Errorf("%s left", p)
		}
	}
	for _, p := range live {
		if !c.exists(p) {
			t.Errorf("%s, used an hour ago, removed", p)
		}
	}
	// Under the cap, the next pass has nothing to do.
	if log := pass(); log != "" {
		t.Fatalf("a second pass: %q", log)
	}
}

// A project whose caches all went leaves only its target's lock, which
// goes with its folder.
func TestAProjectLeftWithOnlyItsLockGoes(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cache", "app")
	release, _ := filelock.LockShared(cargoTargetLock(dir))
	e := &tidyEnv{now: time.Now(), root: root, cacheDisk: fakeDisk(90*gb, 100*gb, 0)}
	e.cacheItems(context.Background())
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("removed a project whose target a job holds")
	}
	release()
	e.cacheItems(context.Background())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the project's folder stayed")
	}
}

func TestCargoTargetCap(t *testing.T) {
	if got := cargoTargetCap(1000 * gb); got != 30*gb {
		t.Errorf("a 1 TB disk: %d", got)
	}
	if got := cargoTargetCap(100 * gb); got != 10*gb {
		t.Errorf("a 100 GB disk: %d", got)
	}
	if got := cargoTargetCap(0); got != 30*gb {
		t.Errorf("an unknown disk: %d", got)
	}
}
