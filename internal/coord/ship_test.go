package coord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// shipFleet is a coordinator with a store of one repository (its snapshot
// refs/takt/snap-1, on main) and a linked worker w1 with a cache of its own.
type shipFleet struct {
	c      *Coordinator
	m      model.Machine
	id     string
	store  string
	cache  string
	commit func(msg string) string // a new commit on the store's main
}

func newShipFleet(t *testing.T, calls map[string]link.Command) *shipFleet {
	t.Helper()
	t.Setenv("GIT_CONFIG_PARAMETERS", "'gc.auto=0' 'maintenance.auto=false'")
	cache := t.TempDir()
	t.Setenv("TAKT_CACHE_DIR", cache)
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	c.StartLoops()
	f := &shipFleet{c: c, m: model.Machine{Name: "w1"}, id: "app-12345678", cache: cache}
	f.store = filepath.Join(c.stateDir, "repos", f.id+".git")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", f.store, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(f.store, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "--bare")
	f.commit = func(msg string) string {
		cmd := exec.Command("git", "-C", f.store, "hash-object", "-w", "--stdin")
		cmd.Stdin = strings.NewReader(strings.Repeat(msg+"\n", 1000))
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		cmd = exec.Command("git", "-C", f.store, "mktree")
		cmd.Stdin = strings.NewReader("100644 blob " + strings.TrimSpace(string(out)) + "\tfile.txt\n")
		tree, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"commit-tree", strings.TrimSpace(string(tree)), "-m", msg}
		if parent, err := exec.Command("git", "-C", f.store, "rev-parse", "--verify", "--quiet", "refs/heads/main").Output(); err == nil {
			args = append(args, "-p", strings.TrimSpace(string(parent)))
		}
		sha := git(args...)
		git("update-ref", "refs/heads/main", sha)
		return sha
	}
	first := f.commit("one")
	git("update-ref", "refs/takt/snap-1", first)
	if calls == nil {
		calls = testWorkerCalls("w1")
	}
	linkWorkerCalls(t, c, "w1", false, calls)
	return f
}

func (f *shipFleet) mirrorRef(ref string) string {
	out, err := exec.Command("git", "-C", gitship.MirrorDir(f.cache, f.id), "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (f *shipFleet) leftovers() []string {
	m, _ := filepath.Glob(filepath.Join(f.cache, "mirrors", "receive-*.bundle"))
	return m
}

// The coordinator streams a snapshot's bundle to the worker as git writes
// it, never whole in its memory, and the worker keeps it on the cache's
// disk while it arrives (not /tmp, often memory). One git breaks off part
// way gives git's error, and the worker discards what it got.
func TestTheCoordinatorStreamsBundlesToWorkers(t *testing.T) {
	f := newShipFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	orig := shipBundleWriter
	t.Cleanup(func() { shipBundleWriter = orig })
	shipBundleWriter = func(_ context.Context, _ string, _, _ []string, w io.Writer) error {
		if _, err := w.Write([]byte("# v2 git bundle\n")); err != nil {
			return err
		}
		for range 500 {
			if u := f.leftovers(); len(u) > 0 {
				if st, err := os.Stat(u[0]); err == nil && st.Size() > 0 {
					return errors.New("git died part way")
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		return errors.New("the worker never saw the bundle's start: it isn't streamed")
	}
	err := f.c.shipBundle(ctx, f.m, model.Job{RepoID: f.id, SnapshotRef: "refs/takt/snap-1"})
	if err == nil || !strings.Contains(err.Error(), "git died part way") {
		t.Fatalf("got %v, want git's error", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(f.leftovers()) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if u := f.leftovers(); len(u) > 0 {
		t.Fatalf("the worker kept a partial bundle: %v", u)
	}
	if got := f.mirrorRef("refs/takt/snap-1"); got != "" {
		t.Fatalf("the worker took a partial bundle: %s", got)
	}
	shipBundleWriter = orig
	if err := f.c.shipBundle(ctx, f.m, model.Job{RepoID: f.id, SnapshotRef: "refs/takt/snap-1"}); err != nil {
		t.Fatalf("ship: %v", err)
	}
	if f.mirrorRef("refs/takt/snap-1") == "" {
		t.Fatal("the worker's mirror lacks the snapshot")
	}
}

// recordBundles makes the coordinator's bundles go through as before, noting
// each one's refs and what it left out.
func recordBundles(t *testing.T) *[][2][]string {
	t.Helper()
	var got [][2][]string
	orig := shipBundleWriter
	t.Cleanup(func() { shipBundleWriter = orig })
	shipBundleWriter = func(ctx context.Context, store string, refs, known []string, w io.Writer) error {
		got = append(got, [2][]string{refs, known})
		return orig(ctx, store, refs, known, w)
	}
	return &got
}

// A worker gets only what its mirror lacks: a follow-up job's bundle is its
// new commit on top of what the machine got before, and a snapshot (or a
// base branch) the mirror has already takes no bundle, only its ref.
func TestWorkersGetOnlyWhatTheirMirrorLacks(t *testing.T) {
	f := newShipFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bundles := recordBundles(t)
	first, _ := gitship.RefCommit(f.store, "refs/takt/snap-1")
	if err := f.c.shipBundle(ctx, f.m, model.Job{RepoID: f.id, SnapshotRef: "refs/takt/snap-1"}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if len(*bundles) != 1 || len((*bundles)[0][1]) != 0 {
		t.Fatalf("the first job's bundles: %v", *bundles)
	}
	// A follow-up: a new commit, with the first as its base branch.
	second := f.commit("two")
	if out, err := exec.Command("git", "-C", f.store, "update-ref", "refs/takt/snap-2", second).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", f.store, "update-ref", "refs/takt/snap-2-base", first).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := f.c.shipBundle(ctx, f.m, model.Job{RepoID: f.id, SnapshotRef: "refs/takt/snap-2", BaseRef: "refs/takt/snap-2-base"}); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	if len(*bundles) != 2 || !slices.Equal((*bundles)[1][0], []string{"refs/takt/snap-2"}) || !slices.Contains((*bundles)[1][1], first) {
		t.Fatalf("the follow-up's bundle: %v", (*bundles)[1:])
	}
	if f.mirrorRef("refs/takt/snap-2") != second || f.mirrorRef("refs/takt/snap-2-base") != first {
		t.Fatal("the worker's mirror lacks the follow-up's refs")
	}
	// The same snapshot again (a retry on the machine): no bundle at all.
	if err := f.c.shipBundle(ctx, f.m, model.Job{RepoID: f.id, SnapshotRef: "refs/takt/snap-2", BaseRef: "refs/takt/snap-2-base"}); err != nil {
		t.Fatalf("again: %v", err)
	}
	if len(*bundles) != 2 {
		t.Fatalf("a snapshot the mirror had took a bundle: %v", (*bundles)[2:])
	}
}

// A worker from before mirror-haves gets the whole history, as it did.
func TestAnOlderWorkerGetsTheWholeHistory(t *testing.T) {
	calls := testWorkerCalls("w1")
	delete(calls, "mirror-haves")
	delete(calls, "receive-snapshot")
	f := newShipFleet(t, calls)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bundles := recordBundles(t)
	for range 2 {
		if err := f.c.shipBundle(ctx, f.m, model.Job{RepoID: f.id, SnapshotRef: "refs/takt/snap-1"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(*bundles) != 2 || len((*bundles)[1][1]) != 0 {
		t.Fatalf("bundles to an older worker: %v", *bundles)
	}
	if f.mirrorRef("refs/takt/snap-1") == "" {
		t.Fatal("the older worker's mirror lacks the snapshot")
	}
}

// Jobs of one repository starting on one machine together take turns, and
// the later ones reuse what the first sent instead of bundling it again.
func TestBundlesOfOneRepositoryToAMachineTakeTurns(t *testing.T) {
	f := newShipFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var bundles atomic.Int32
	orig := shipBundleWriter
	t.Cleanup(func() { shipBundleWriter = orig })
	shipBundleWriter = func(ctx context.Context, store string, refs, known []string, w io.Writer) error {
		bundles.Add(1)
		time.Sleep(200 * time.Millisecond) // a big bundle
		return orig(ctx, store, refs, known, w)
	}
	errs := make(chan error, 3)
	for i := range 3 {
		go func() {
			errs <- f.c.shipBundle(ctx, f.m, model.Job{ID: fmt.Sprint(i), RepoID: f.id, SnapshotRef: "refs/takt/snap-1"})
		}()
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := bundles.Load(); n != 1 {
		t.Fatalf("%d bundles of one snapshot to one machine", n)
	}
}
