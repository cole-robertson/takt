package worker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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

func names(items []tidyItem) map[string]bool {
	m := map[string]bool{}
	for _, it := range items {
		m[it.what] = it.expired
	}
	return m
}

// Checkouts piled up on every worker (on a Windows machine, under
// %LOCALAPPDATA%\takt\cache\worktrees): a job's checkout goes a day after
// the job ended and its record a week after, sooner under pressure, and
// never while an attempt of the job runs.
func TestJobCheckoutsGoOnceTheJobEndedAndAged(t *testing.T) {
	root, jobs := t.TempDir(), t.TempDir()
	now := time.Now()
	day := 24 * time.Hour
	at := func(p string, age time.Duration) {
		ts := now.Add(-age)
		_ = os.Chtimes(p, ts, ts)
	}
	// checkout makes a job's checkout, with a read-only file as git leaves
	// its objects, and its attempt's runtime directory, ended age ago (or
	// still running).
	checkout := func(job string, age time.Duration, running bool) (dir, record string) {
		dir = filepath.Join(root, "worktrees", "repo1", job)
		obj := filepath.Join(dir, ".git", "objects", "ab", "cdef")
		if err := os.MkdirAll(filepath.Dir(obj), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(obj, []byte("blob"), 0o444)
		record = filepath.Join(jobs, job+"-r0")
		_ = os.MkdirAll(record, 0o755)
		if !running {
			res := filepath.Join(record, "result.json")
			_ = os.WriteFile(res, []byte(`{"exit_code":0}`), 0o600)
			at(res, age)
		}
		at(dir, 2*day) // made when the job started
		at(record, age)
		return dir, record
	}
	old, oldRecord := checkout("20261120-100000-aaaaaaaa", 10*day, false)
	yesterday, yesterdayRecord := checkout("20261129-100000-bbbbbbbb", 30*time.Hour, false)
	ended, _ := checkout("20261130-100000-cccccccc", 5*time.Hour, false)
	justEnded, _ := checkout("20261130-140000-dddddddd", 5*time.Minute, false)
	running, runningRecord := checkout("20261128-100000-eeeeeeee", 2*day, true)
	// A checkout with no record (a Windows VM's host copies it into the VM).
	loose := filepath.Join(root, "worktrees", "repo2", "20261125-100000-ffffffff")
	_ = os.MkdirAll(loose, 0o755)
	at(loose, 5*day)

	e := &tidyEnv{now: now, root: root, jobs: jobs}
	got := names(e.checkoutItems(context.Background()))
	what := func(p string) string {
		if strings.HasPrefix(p, jobs) {
			return "the record of job " + strings.TrimSuffix(filepath.Base(p), "-r0") + " (" + filepath.Base(p) + ")"
		}
		return "the checkout of job " + filepath.Base(p)
	}
	want := map[string]bool{
		what(old): true, what(oldRecord): true, // ended 10 days ago
		what(yesterday): true, what(yesterdayRecord): false, // the checkout's day is over, the record's week isn't
		what(ended): false, // within its day: only under pressure
		what(loose): true,
	}
	for p, expired := range want {
		if e, ok := got[p]; !ok || e != expired {
			t.Errorf("%s: listed %v, expired %v; want expired %v", p, ok, e, expired)
		}
	}
	for _, kept := range []string{justEnded, running, runningRecord} {
		if _, ok := got[what(kept)]; ok {
			t.Errorf("listed %s, which must stay", what(kept))
		}
	}

	// A pass with room removes only the expired ones, read-only files and all.
	e.cacheDisk = fakeDisk(50*gb, 100*gb, 0)
	runTidy(context.Background(), []tidyStep{{list: e.checkoutItems}}, &bytes.Buffer{})
	for _, p := range []string{old, oldRecord, yesterday, loose} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s not removed: %v", p, err)
		}
	}
	for _, p := range []string{yesterdayRecord, ended, justEnded, running, runningRecord} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %s", p)
		}
	}
	// Under pressure the ended checkout goes too, but never the running one.
	e.cacheDisk = fakeDisk(1*gb, 100*gb, 0)
	runTidy(context.Background(), []tidyStep{{list: e.checkoutItems}}, &bytes.Buffer{})
	if _, err := os.Stat(ended); !os.IsNotExist(err) {
		t.Errorf("under pressure %s stayed", ended)
	}
	if _, err := os.Stat(running); err != nil {
		t.Error("under pressure the running job's checkout went")
	}
	// A repository with no checkouts left goes on the next pass.
	_ = os.RemoveAll(loose)
	e.checkoutItems(context.Background())
	if _, err := os.Stat(filepath.Dir(loose)); !os.IsNotExist(err) {
		t.Error("an empty repository directory stayed")
	}
}

// A mirror nothing shipped to or checked out of for two weeks goes, as the
// stores worktrees had of their own before they shared their repository's
// do; under pressure a younger one goes too, but never one with a checkout
// left or one used minutes ago. A bundle left half received goes after a
// day.
func TestIdleMirrorsGo(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	day := 24 * time.Hour
	mirror := func(id string, age time.Duration) string {
		dir := filepath.Join(root, "mirrors", id+".git")
		for _, sub := range []string{"refs/takt", "objects/pack"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_ = os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
		ts := now.Add(-age)
		for _, p := range []string{dir, filepath.Join(dir, "refs/takt"), filepath.Join(dir, "objects/pack"), filepath.Join(dir, "HEAD")} {
			_ = os.Chtimes(p, ts, ts)
		}
		return dir
	}
	idle := mirror("fix-pr-1-0505b4fe", 20*day)
	used := mirror("app-11111111", 2*day)
	checkedOut := mirror("lib-22222222", 20*day)
	_ = os.MkdirAll(filepath.Join(root, "worktrees", "lib-22222222", "20261201-100000-aaaaaaaa"), 0o755)
	stale := filepath.Join(root, "mirrors", "receive-1.bundle")
	fresh := filepath.Join(root, "mirrors", "receive-2.bundle")
	for p, age := range map[string]time.Duration{stale: 2 * day, fresh: time.Hour} {
		_ = os.WriteFile(p, []byte("# v2 git bundle\n"), 0o644)
		ts := now.Add(-age)
		_ = os.Chtimes(p, ts, ts)
	}

	justUsed := mirror("web-33333333", 5*time.Minute)

	// With room, only the idle mirror and the stale bundle go.
	e := &tidyEnv{now: now, root: root, cacheDisk: fakeDisk(50*gb, 100*gb, 0)}
	runTidy(context.Background(), []tidyStep{{list: e.mirrorItems}}, &bytes.Buffer{})
	for _, p := range []string{idle, stale} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s not removed: %v", p, err)
		}
	}
	for _, p := range []string{used, checkedOut, fresh, justUsed} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %s", p)
		}
	}
	// Under pressure the one used two days ago goes too; never one with a
	// checkout left, nor one used minutes ago.
	e.cacheDisk = fakeDisk(1*gb, 100*gb, 0)
	runTidy(context.Background(), []tidyStep{{list: e.mirrorItems}}, &bytes.Buffer{})
	if _, err := os.Stat(used); !os.IsNotExist(err) {
		t.Errorf("under pressure %s stayed", used)
	}
	for _, p := range []string{checkedOut, fresh, justUsed} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %s", p)
		}
	}
}
