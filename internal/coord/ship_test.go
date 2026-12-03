package coord

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/gitship"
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

func newShipFleet(t *testing.T) *shipFleet {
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
	linkWorker(t, c, "w1", false)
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
	f := newShipFleet(t)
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
