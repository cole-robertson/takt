//go:build !windows

package worker

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const gb = uint64(1 << 30)

// fakeDisk is a disk whose free space grows by what each removal frees.
func fakeDisk(free, size, takt uint64) *tidyDisk {
	d := &tidyDisk{name: "the fake disk", free: free, size: size, takt: takt}
	d.stat = func() (uint64, uint64, bool) { return d.free, d.size, true }
	return d
}

// item frees n GB of d when removed and records it in removed.
func fakeItem(name string, d *tidyDisk, n uint64, age time.Duration, expired bool, removed *[]string) tidyItem {
	return tidyItem{what: name, kind: tidyCaches, disk: d, used: time.Now().Add(-age), expired: expired,
		remove: func(context.Context) error {
			*removed = append(*removed, name)
			d.free += n * gb
			return nil
		}}
}

func steps(lists ...[]tidyItem) []tidyStep {
	var out []tidyStep
	for _, l := range lists {
		l := l
		out = append(out, tidyStep{list: func(context.Context) []tidyItem { return l }})
	}
	return out
}

// Under pressure the steps go in order, least recently used first within
// each, and stop as soon as the disk is back within budget; expired things
// go anyway.
func TestTidyGoesInOrderAndStopsOnceUnderBudget(t *testing.T) {
	d := fakeDisk(5*gb, 100*gb, 0) // 5% free: short of 15%
	var removed []string
	rep := runTidy(context.Background(), steps(
		[]tidyItem{
			fakeItem("build cache, recent", d, 2, time.Hour*5, false, &removed),
			fakeItem("build cache, older", d, 2, time.Hour*30, false, &removed),
		},
		[]tidyItem{
			fakeItem("image b", d, 3, 2*24*time.Hour, false, &removed),
			fakeItem("image a", d, 3, 3*24*time.Hour, false, &removed),
		},
		[]tidyItem{
			fakeItem("cache, still fresh", d, 10, 4*time.Hour, false, &removed),
			fakeItem("cache, a month unused", d, 1, 30*24*time.Hour, true, &removed),
		},
	), &bytes.Buffer{})
	// 5 + 2 + 2 = 9, + 3 = 12, + 3 = 15: within budget; the fresh cache stays,
	// the month-old one goes all the same.
	want := []string{"build cache, older", "build cache, recent", "image a", "image b", "cache, a month unused"}
	if !slices.Equal(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	if rep.total() != 11*gb {
		t.Errorf("reported %d GB freed", rep.total()/gb)
	}
}

// With room to spare only expired things go.
func TestTidyWithRoomRemovesOnlyExpired(t *testing.T) {
	d := fakeDisk(50*gb, 100*gb, 10*gb)
	var removed []string
	runTidy(context.Background(), steps([]tidyItem{
		fakeItem("old", d, 1, 20*24*time.Hour, true, &removed),
		fakeItem("young", d, 1, 4*time.Hour, false, &removed),
	}), &bytes.Buffer{})
	if !slices.Equal(removed, []string{"old"}) {
		t.Fatalf("removed %v", removed)
	}
}

// Takt's files over a quarter of the disk count as pressure even with
// plenty free, until enough of them go.
func TestTidyKeepsTaktWithinItsShareOfTheDisk(t *testing.T) {
	d := fakeDisk(60*gb, 100*gb, 30*gb)
	var removed []string
	runTidy(context.Background(), steps([]tidyItem{
		fakeItem("oldest", d, 3, 9*24*time.Hour, false, &removed),
		fakeItem("older", d, 3, 8*24*time.Hour, false, &removed),
		fakeItem("newest", d, 3, 5*time.Hour, false, &removed),
	}), &bytes.Buffer{})
	if !slices.Equal(removed, []string{"oldest", "older"}) {
		t.Fatalf("removed %v (Takt now takes %d GB)", removed, d.takt/gb)
	}
}

func TestTidyReportsLargePassesToTheCoordinator(t *testing.T) {
	var events []string
	old := ReportEvent
	ReportEvent = func(_ context.Context, kind, text string) error {
		events = append(events, kind+": "+text)
		return nil
	}
	defer func() { ReportEvent = old }()

	rep := tidyReport{}
	rep.add(tidyImages, 8*gb)
	rep.add(tidyBuildCache, 30*gb)
	reportTidy(context.Background(), "flow", rep)
	small := tidyReport{}
	small.add(tidyCaches, 4*gb)
	reportTidy(context.Background(), "flow", small)
	// Pruning the shared build cache is always reported, however little it freed.
	shared := tidyReport{}
	shared.add(tidyBuildCache, gb)
	reportTidy(context.Background(), "flow", shared)
	want := []string{
		"disk: freed 38 GB on flow: old images; pruned Docker's shared build cache older than 7 days",
		"disk: freed 1 GB on flow: pruned Docker's shared build cache older than 7 days",
	}
	if !slices.Equal(events, want) {
		t.Fatalf("events %q", events)
	}
	three := tidyReport{}
	three.add(tidyVMImages, gb)
	three.add(tidyOrphans, gb)
	three.add(tidyCaches, gb)
	if got := three.message("m"); got != "freed 3 GB on m: old leftover containers and volumes, project caches and VM images" {
		t.Errorf("message %q", got)
	}
}

// --- Docker, faked ----------------------------------------------------------

type fakeDocker struct {
	images     []dImage
	containers []dContainer
	volumes    []dVolume
	removed    []string
}

func (f *fakeDocker) Images(context.Context) ([]dImage, error)         { return f.images, nil }
func (f *fakeDocker) Containers(context.Context) ([]dContainer, error) { return f.containers, nil }
func (f *fakeDocker) Volumes(context.Context) ([]dVolume, error)       { return f.volumes, nil }
func (f *fakeDocker) PruneBuildCache(_ context.Context, d time.Duration) error {
	f.removed = append(f.removed, "build cache "+d.String())
	return nil
}
func (f *fakeDocker) RemoveImage(_ context.Context, ref string) error {
	f.removed = append(f.removed, "image "+ref)
	return nil
}
func (f *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	f.removed = append(f.removed, "container "+id)
	return nil
}
func (f *fakeDocker) RemoveVolume(_ context.Context, name string) error {
	f.removed = append(f.removed, "volume "+name)
	return nil
}
func (f *fakeDocker) TaktBytes(context.Context) uint64 { return 0 }

func names(items []tidyItem) map[string]bool {
	m := map[string]bool{}
	for _, it := range items {
		m[it.what] = it.expired
	}
	return m
}

func TestImagesTidyOnlyTaktsAndKeepEachProjectsNewest(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	day := 24 * time.Hour
	imgs := []dImage{
		{ID: "sha256:ruby", Tags: []string{"ruby:3.3"}, Created: ago(300 * day)},
		{ID: "sha256:mine", Tags: []string{"myapp:dev", "takt/app:shared"}, Created: ago(30 * day)}, // the user's name stays; Takt's goes
		{ID: "sha256:new", Tags: []string{"takt/app:new"}, Created: ago(20 * day)},
		{ID: "sha256:week", Tags: []string{"takt/app:week"}, Created: ago(10 * day)},
		{ID: "sha256:fresh", Tags: []string{"takt/app:fresh"}, Created: ago(3 * day)},
		{ID: "sha256:running", Tags: []string{"takt/app:running"}, Created: ago(40 * day)},
		{ID: "sha256:other", Tags: []string{"takt/other:only"}, Created: ago(90 * day)},
		{ID: "sha256:u1", Tags: []string{"takt-user:gonebase"}, Created: ago(1 * day), Labels: map[string]string{"takt.base": "sha256:deleted"}},
		{ID: "sha256:u2", Tags: []string{"takt-user:onruby"}, Created: ago(1 * day), Labels: map[string]string{"takt.user-of": "docker.io-library-ruby-3.3"}},
		{ID: "sha256:u3", Tags: []string{"takt-user:onweek"}, Created: ago(1 * day), Labels: map[string]string{"takt.base": "sha256:week"}},
		{ID: "sha256:u4", Tags: []string{"takt-user:legacygone"}, Created: ago(1 * day), Labels: map[string]string{"takt.user-of": "takt-gone-abc"}},
		{ID: "sha256:u5", Tags: []string{"takt-user:idle"}, Created: ago(9 * day), Labels: map[string]string{"takt.base": "sha256:new"}},
		{ID: "sha256:pull", Tags: []string{"127.0.0.1:41234/takt/app:abc-amd64"}, Created: ago(1 * day)},
		{ID: "sha256:dangling", Labels: map[string]string{"takt.repo": "app"}, Created: ago(1 * day)},
		{ID: "sha256:foreign-dangling", Created: ago(100 * day)},
	}
	ctrs := []dContainer{{ID: "c1", State: "running", ImageID: "sha256:running"}}
	// "new" was used an hour ago by a job, by its marker: the project's newest.
	marker := func(id string) time.Time {
		if id == "sha256:new" {
			return ago(time.Hour * 5)
		}
		return time.Time{}
	}
	items := planImages(imgs, ctrs, now, marker, func(ref, what string, used time.Time, expired bool) tidyItem {
		return tidyItem{what: what, used: used, expired: expired}
	})
	got := names(items)
	want := map[string]bool{
		"takt/app:shared":                    true,  // a month unused
		"takt/app:week":                      true,  // ten days
		"takt/app:fresh":                     false, // within its week: only under pressure
		"takt-user:gonebase":                 true,
		"takt-user:onweek":                   true, // its base goes on this pass
		"takt-user:legacygone":               true,
		"takt-user:onruby":                   false, // its base is here: only under pressure
		"takt-user:idle":                     true,
		"127.0.0.1:41234/takt/app:abc-amd64": true,
		"untagged Takt image dangling":       true,
	}
	for k, v := range want {
		if e, ok := got[k]; !ok || e != v {
			t.Errorf("%s: listed %v expired %v, want expired %v", k, ok, e, v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("listed %s, which must stay", k) // ruby, myapp, takt/app:new, running, other
		}
	}
}

func TestContainersAndVolumesTidyOnlyTaktOrphans(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	f := &fakeDocker{
		containers: []dContainer{
			{ID: "job-exited", State: "exited", Labels: map[string]string{"takt.job": "j1"}, Created: ago(5 * time.Hour), Finished: ago(2 * time.Hour)},
			{ID: "job-just-exited", State: "exited", Labels: map[string]string{"takt.job": "j2"}, Created: ago(5 * time.Hour), Finished: ago(time.Minute)},
			{ID: "job-running", State: "running", Labels: map[string]string{"takt.job": "j3"}, Created: ago(9 * time.Hour), Volumes: []string{"takt-app-cache"}},
			{ID: "job-created", State: "created", Labels: map[string]string{"takt.job": "j4"}, Created: ago(3 * time.Hour)},
			{ID: "sidecar", State: "exited", Labels: map[string]string{"com.docker.compose.project": "takt-20261130-101010-abcd1234-r1"}, Finished: ago(3 * time.Hour)},
			{ID: "users-own", State: "exited", Labels: map[string]string{"takt.repo": "app"}, Finished: ago(30 * time.Hour)}, // image labels, not a job's
			{ID: "users-compose", State: "exited", Labels: map[string]string{"com.docker.compose.project": "takt-dev"}, Finished: ago(30 * time.Hour)},
		},
		volumes: []dVolume{
			{Name: "takt-app-cache", Created: ago(50 * time.Hour)}, // mounted
			{Name: "takt-app-cargo-target-0123456789ab", Created: ago(50 * time.Hour)},
			{Name: "takt-lib-cargo-registry", Created: ago(50 * time.Hour)},
			{Name: "takt-20261130-101010-abcd1234-r1_pgdata", Labels: map[string]string{"com.docker.compose.project": "takt-20261130-101010-abcd1234-r1"}, Created: ago(3 * time.Hour)},
			{Name: "takt-dev_pgdata", Labels: map[string]string{"com.docker.compose.project": "takt-dev"}, Created: ago(300 * time.Hour)},
			{Name: "mydata", Created: ago(300 * time.Hour)},
			{Name: "takt-app-vol-root-.cache", Created: ago(300 * time.Hour)}, // a project cache
			{Name: "takt-fresh-cache", Created: ago(time.Minute)},
		},
	}
	e := &tidyEnv{now: now, root: t.TempDir(), docker: f}
	gotC := names(e.containerItems(context.Background()))
	wantC := []string{"stopped job container job-exited", "stopped job container job-created", "stopped job container sidecar"}
	if len(gotC) != len(wantC) {
		t.Errorf("containers %v, want %v", gotC, wantC)
	}
	for _, w := range wantC {
		if !gotC[w] {
			t.Errorf("container %q not listed as an orphan: %v", w, gotC)
		}
	}
	gotV := names(e.orphanVolumeItems(context.Background()))
	wantV := []string{"volume takt-app-cargo-target-0123456789ab", "volume takt-lib-cargo-registry", "volume takt-20261130-101010-abcd1234-r1_pgdata"}
	if len(gotV) != len(wantV) {
		t.Errorf("volumes %v, want %v", gotV, wantV)
	}
	for _, w := range wantV {
		if !gotV[w] {
			t.Errorf("volume %q not listed as an orphan: %v", w, gotV)
		}
	}
}

func TestProjectCachesGoByAgeOrUnderPressure(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	mk := func(rel string, age time.Duration) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Join(p, "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		_ = os.Chtimes(p, at, at)
		return p
	}
	day := 24 * time.Hour
	month := mk("cache/app/cache", 30*day)
	target := mk("cache/app/cargo-target", 5*time.Hour)
	legacy := mk("cache/app/cargo-target-0123456789ab", 2*time.Hour) // replaced by cargo-target
	week := mk("cache/lib/cache", 7*day)
	recent := mk("cache/lib/cargo-registry", time.Hour)
	mounted := mk("cache/web/cache", 20*day)
	checkout := mk("worktrees/app/job-1", 50*day) // not a cache
	f := &fakeDocker{
		containers: []dContainer{{ID: "c", State: "running", Binds: []string{mounted}}},
		volumes: []dVolume{
			{Name: "takt-lib-vol-opt-sdk", Created: now.Add(-60 * day)}, // lib was used a week ago
			{Name: "takt-gone-vol-opt-sdk", Created: now.Add(-60 * day)},
			{Name: "takt-x-vol-y", Labels: map[string]string{"takt.cache": "volume", "takt.project": "web"}, Created: now.Add(-60 * day)},
		},
	}
	f.containers[0].Volumes = []string{"takt-x-vol-y"}
	e := &tidyEnv{now: now, root: root, docker: f}
	got := names(e.cacheItems(context.Background()))
	want := map[string]bool{month: true, legacy: true, week: false, target: false, "volume takt-gone-vol-opt-sdk": true}
	for k, v := range want {
		if e, ok := got[k]; !ok || e != v {
			t.Errorf("%s: listed %v expired %v, want expired %v", k, ok, e, v)
		}
	}
	// lib's image volume counts as used when lib's caches were: an hour ago.
	for _, kept := range []string{recent, mounted, checkout, "volume takt-x-vol-y", "volume takt-lib-vol-opt-sdk"} {
		if _, ok := got[kept]; ok {
			t.Errorf("listed %s, which must stay", kept)
		}
	}
	// A pass with room removes only the expired ones.
	e.cacheDisk = fakeDisk(50*gb, 100*gb, 0)
	runTidy(context.Background(), []tidyStep{{list: e.cacheItems}}, &bytes.Buffer{})
	for _, p := range []string{month, legacy} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s not removed", p)
		}
	}
	for _, p := range []string{target, week, recent, mounted, checkout} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %s", p)
		}
	}
	if !slices.Contains(f.removed, "volume takt-gone-vol-opt-sdk") || slices.Contains(f.removed, "volume takt-lib-vol-opt-sdk") {
		t.Errorf("volumes removed: %v", f.removed)
	}
}

// Docker's build cache is shared, so a pass prunes it only as a last
// resort: after all of Takt's own steps, with less than 5% of the disk free.
func TestSharedBuildCacheIsOnlyTheLastResort(t *testing.T) {
	for _, c := range []struct {
		free uint64
		want []string
	}{
		{10, []string{"VM image"}},                        // short, but not nearly full
		{2, []string{"VM image", "build cache 168h0m0s"}}, // 2 + 1: still under 5%
		{4, []string{"VM image"}},                         // 4 + 1: back at 5%
		{50, nil},                                         // room: nothing within its age goes
	} {
		d := fakeDisk(c.free*gb, 100*gb, 0)
		f := &fakeDocker{}
		e := &tidyEnv{now: time.Now(), root: t.TempDir(), docker: &pruneFreer{fakeDocker: f, d: d}, cacheDisk: d, dockerDisk: d}
		e.vmImages = func(e *tidyEnv, _ context.Context) []tidyItem {
			return []tidyItem{{what: "VM image", disk: d, used: time.Now().Add(-48 * time.Hour), remove: func(context.Context) error {
				f.removed = append(f.removed, "VM image")
				d.free += gb
				return nil
			}}}
		}
		runTidy(context.Background(), e.steps(), &bytes.Buffer{})
		if !slices.Equal(f.removed, c.want) {
			t.Errorf("%d GB free: removed %v, want %v", c.free, f.removed, c.want)
		}
	}
}

// The budget counts only what the policy may remove: not the registry,
// mirrors or checkouts, nor a VM image the machine needs.
func TestTaktsShareCountsOnlyWhatThePolicyCanRemove(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, bytes.Repeat([]byte{1}, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("registry/blobs/sha256/x", 4<<20)
	write("mirrors/app.git/objects/pack/p", 4<<20)
	write("worktrees/app/job/file", 4<<20)
	write("cache/app/cache/npm/blob", 1<<20)
	d := fakeDisk(50*gb, 100*gb, 0)
	e := &tidyEnv{now: time.Now(), root: root, cacheDisk: d}
	e.vmImages = func(e *tidyEnv, _ context.Context) []tidyItem {
		return []tidyItem{{what: "old VM image", disk: d, bytes: 2 << 20}} // a needed one is never listed
	}
	e.measure(context.Background())
	want := dirBytes(filepath.Join(root, "cache")) + 2<<20
	if d.takt != want || want < 3<<20 || want > 4<<20 {
		t.Fatalf("Takt's share %d, want %d: only the project caches and the VM image it may drop", d.takt, want)
	}
}

type pruneFreer struct {
	*fakeDocker
	d *tidyDisk
}

func (p *pruneFreer) PruneBuildCache(ctx context.Context, age time.Duration) error {
	p.d.free += 3 * gb
	return p.fakeDocker.PruneBuildCache(ctx, age)
}

func TestCargoTargetIsOnePerProject(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		fp := filepath.Join(p, "debug", ".fingerprint", "ring-1234")
		_ = os.MkdirAll(fp, 0o755)
		_ = os.WriteFile(filepath.Join(fp, "run-build-script-build-script-build"), []byte("x"), 0o644)
		_ = os.WriteFile(filepath.Join(fp, "lib-ring"), []byte("x"), 0o644)
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
		return p
	}
	old := mk("cargo-target-aaaaaaaaaaaa", 48*time.Hour)
	mk("cargo-target-bbbbbbbbbbbb", time.Hour)
	ctx := context.Background()
	prepareCargoTarget(ctx, dir, "img1")
	target := filepath.Join(dir, cargoTarget)
	fp := filepath.Join(target, "debug", ".fingerprint", "ring-1234")
	if _, err := os.Stat(filepath.Join(fp, "lib-ring")); err != nil {
		t.Fatalf("the newest per-image target wasn't reused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fp, "run-build-script-build-script-build")); !os.IsNotExist(err) {
		t.Error("build scripts don't run again in a target from another image")
	}
	if _, err := os.Stat(old); err != nil {
		t.Error("migration removed the older target itself; the disk policy does that")
	}
	// The same image again keeps every build script's result.
	_ = os.WriteFile(filepath.Join(fp, "run-build-script-build-script-build"), []byte("x"), 0o644)
	prepareCargoTarget(ctx, dir, "img1")
	if _, err := os.Stat(filepath.Join(fp, "run-build-script-build-script-build")); err != nil {
		t.Error("the same image ran build scripts again")
	}
	// Another image runs them again, in the same dir.
	prepareCargoTarget(ctx, dir, "img2")
	if _, err := os.Stat(filepath.Join(fp, "run-build-script-build-script-build")); !os.IsNotExist(err) {
		t.Error("a new image kept build-script results")
	}
	if _, err := os.Stat(filepath.Join(fp, "lib-ring")); err != nil {
		t.Error("a new image threw the compiled crates away")
	}
}

func TestLegacyTargetsGoOnceTheProjectHasItsOne(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cache", "app")
	for _, n := range []string{"cargo-target-aaaaaaaaaaaa", "cargo-target-bbbbbbbbbbbb"} {
		_ = os.MkdirAll(filepath.Join(dir, n), 0o755)
	}
	prepareCargoTarget(context.Background(), dir, "img")
	e := &tidyEnv{now: time.Now(), root: root, cacheDisk: fakeDisk(90*gb, 100*gb, 0)}
	runTidy(context.Background(), e.steps(), &bytes.Buffer{})
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, en := range entries {
		left = append(left, en.Name())
	}
	if !slices.Equal(left, []string{cargoTarget}) {
		t.Fatalf("left %v", left)
	}
}

func TestBuildCachesFollowTheCacheDir(t *testing.T) {
	big := t.TempDir()
	t.Setenv("TAKT_CACHE_DIR", big)
	if got := buildCacheDir("app"); got != filepath.Join(big, "cache", "app") {
		t.Fatalf("build cache dir %q", got)
	}
	touchCache(big)
	if info, _ := os.Stat(big); time.Since(info.ModTime()) > time.Minute {
		t.Error("touchCache didn't mark it used")
	}
	if !inUse("/a/b", map[string]bool{"/a/b/c": true}) || inUse("/a/b", map[string]bool{"/a/bc": true}) {
		t.Error("inUse matches by path prefix only on whole components")
	}
}

// --- VM images --------------------------------------------------------------

func TestWindowsImageGoesWhenOldOrUnwanted(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "images", "cur")
	older := filepath.Join(dir, "images", "older")
	_ = os.MkdirAll(cur, 0o755)
	_ = os.MkdirAll(older, 0o755)
	day := 24 * time.Hour
	now := time.Now()
	e := &tidyEnv{now: now, root: t.TempDir()}
	img := func(format int, built time.Duration) *winImage {
		return &winImage{Format: format, BuiltAt: now.Add(-built), Dir: cur}
	}
	cases := []struct {
		name string
		w    winTidy
		want map[string]bool
	}{
		{"in use", winTidy{dir: dir, wanted: true, current: img(winImageFormat, 40*day)}, map[string]bool{"Windows image older": true}},
		{"busy", winTidy{dir: dir, wanted: false, busy: true, current: img(winImageFormat, 40*day)}, map[string]bool{}},
		{"old format", winTidy{dir: dir, wanted: true, current: img(winImageFormat-1, day)}, map[string]bool{"Windows image cur": true, "Windows image older": true}},
		{"off, recent", winTidy{dir: dir, wanted: false, current: img(winImageFormat, 3*day)}, map[string]bool{"Windows image cur": false, "Windows image older": true}},
		{"off, a month", winTidy{dir: dir, wanted: false, current: img(winImageFormat, 40*day)}, map[string]bool{"Windows image cur": true, "Windows image older": true}},
	}
	for _, c := range cases {
		got := names(windowsImageItems(e, c.w))
		if len(got) != len(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
			continue
		}
		for k, v := range c.want {
			if e, ok := got[k]; !ok || e != v {
				t.Errorf("%s: %s listed %v expired %v, want %v", c.name, k, ok, e, v)
			}
		}
	}
	// A job's use counts, not only the build.
	markUsed(filepath.Join(dir, "last-used"))
	got := names(windowsImageItems(e, winTidy{dir: dir, wanted: false, current: img(winImageFormat, 40*day)}))
	if got["Windows image cur"] {
		t.Error("an image a job used today counts as unused")
	}
}

func TestTartImagesTheSettingsNeedStay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TART_HOME", home)
	now := time.Now()
	day := 24 * time.Hour
	mk := func(ref string, age time.Duration) tartEntry {
		p := tartRefPath(home, ref)
		_ = os.MkdirAll(p, 0o755)
		at := now.Add(-age)
		_ = os.Chtimes(p, at, at)
		return tartEntry{Name: ref, Path: p}
	}
	base := "ghcr.io/cirruslabs/macos-tahoe-base"
	live := mk(base+"@sha256:live", 90*day)
	oldDigest := mk(base+"@sha256:old", 60*day)
	_ = os.Symlink(live.Path, tartRefPath(home, base+":latest"))
	tag := tartEntry{Name: base + ":latest", Path: tartRefPath(home, base+":latest")}
	retired := mk("ghcr.io/cirruslabs/macos-sequoia-xcode@sha256:x", 40*day)
	recentOld := mk("ghcr.io/cirruslabs/macos-sequoia-base@sha256:y", 5*day)
	used := mk("ghcr.io/cirruslabs/macos-sequoia-base@sha256:z", 50*day)
	root := t.TempDir()
	markUsed(tartUseMarker(root, used.Name)) // a job used it today
	e := &tidyEnv{now: now, root: root}
	got := names(tartImageItems(e, []tartEntry{live, oldDigest, tag, retired, recentOld, used}, []string{base + ":latest"}))
	want := map[string]bool{"Tart image " + oldDigest.Name: true, "Tart image " + retired.Name: true, "Tart image " + recentOld.Name: false}
	if len(got) != len(want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	for k, v := range want {
		if e, ok := got[k]; !ok || e != v {
			t.Errorf("%s: listed %v expired %v, want %v", k, ok, e, v)
		}
	}
}

// --- The Mac's Linux VM -------------------------------------------------------

func TestTidyInLinuxVMReadsWhatTheVMFreed(t *testing.T) {
	old := linuxVMTidy
	defer func() { linuxVMTidy = old }()
	linuxVMTidy = func(context.Context) (string, error) {
		return "some log line\n{\"freed\":{\"images\":6442450944}}\n", nil
	}
	var log bytes.Buffer
	rep := tidyInLinuxVM(context.Background(), &log)
	if rep.Freed[tidyImages] != 6*gb || !strings.Contains(log.String(), "in the Linux VM") {
		t.Fatalf("report %v, log %q", rep, log.String())
	}
	linuxVMTidy = func(context.Context) (string, error) { return "", errVMNotRunning }
	log.Reset()
	if rep := tidyInLinuxVM(context.Background(), &log); rep.total() != 0 || log.Len() != 0 {
		t.Errorf("a stopped VM: report %v, log %q", rep, log.String())
	}
	linuxVMTidy = func(context.Context) (string, error) { return "", errors.New("exit status 2") }
	log.Reset()
	if rep := tidyInLinuxVM(context.Background(), &log); rep.total() != 0 || !strings.Contains(log.String(), "couldn't tidy") {
		t.Errorf("a failing VM: report %v, log %q", rep, log.String())
	}
}

func TestTaktDockerBytesCountsOnlyWhatThePolicyCanFree(t *testing.T) {
	df := `{"Images":[
	  {"Repository":"takt/app","Tag":"new","UniqueSize":"8GB","CreatedAt":"2026-11-30 22:00:00 +0100 CET"},
	  {"Repository":"takt/app","Tag":"old","UniqueSize":"1GB","CreatedAt":"2026-11-20 22:00:00 +0100 CET"},
	  {"Repository":"takt-user","Tag":"b","UniqueSize":"2GB","CreatedAt":"2026-11-30 22:00:00 +0100 CET"},
	  {"Repository":"postgres","Tag":"16","UniqueSize":"5GB","CreatedAt":"2026-11-30 22:00:00 +0100 CET"}],
	 "Volumes":[{"Name":"takt-app-cache","Labels":"","Size":"3GB"},{"Name":"mydata","Labels":"","Size":"9GB"}],
	 "BuildCache":[{"Size":"7GB"}]}`
	got := taktDockerBytes(df)
	// The old app image, the job user's image and the old cache volume:
	// not the project's newest, not postgres, not the shared build cache.
	want := uint64(parseDockerSize("1GB")+parseDockerSize("2GB")+parseDockerSize("3GB")) << 20
	if got != want {
		t.Fatalf("got %d want %d", got, want)
	}
}
