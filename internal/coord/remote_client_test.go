package coord

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/filelock"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// remoteFleet starts a coordinator with its link port on a real TLS
// listener and returns a client that reaches it the way the CLI on gpubox
// does: over HTTPS, pinned to the coordinator's key, with gpubox's token.
func remoteFleet(t *testing.T) (*Coordinator, link.WorkerConfig) {
	t.Helper()
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = c.ServeLink(ctx, "127.0.0.1:0") }()
	port := ""
	for i := 0; port == "" && i < 400; i++ {
		time.Sleep(5 * time.Millisecond)
		c.mu.Lock()
		port = c.linkPort
		c.mu.Unlock()
	}
	if port == "" {
		t.Fatal("the link port never came up")
	}
	c.StartLoops()
	tok, _ := c.tokens.mint()
	if _, err := c.tokens.auth(tok, link.Hello{Machine: "gpubox"}); err != nil {
		t.Fatal(err)
	}
	// The first address is dead: the client goes on to the next, as a
	// worker off the LAN does.
	cfg := link.WorkerConfig{
		URL:   "https://127.0.0.1:1",
		URLs:  []string{"https://127.0.0.1:1", "https://127.0.0.1:" + port},
		Token: tok, Pin: c.linkPin, Name: "gpubox",
	}
	return c, cfg
}

func TestAnotherMachineSubmitsWaitsReadsLogsAndCancelsOverHTTPS(t *testing.T) {
	hostJobs(t)
	c, cfg := remoteFleet(t)
	linkWorker(t, c, "workstation", true)
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st, err := cl.Status(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(st.Machines) == 0 {
		t.Fatal("status listed no machines")
	}
	ms, err := cl.Machines(ctx)
	if err != nil || len(ms) == 0 {
		t.Fatalf("machines: %v %v", ms, err)
	}

	j, err := cl.Submit(ctx, model.Job{Command: "echo from-gpubox; echo line-two", Kind: "remote-echo", Needs: model.Needs{Cores: 1, MemMB: 128}, SubmitterPID: os.Getpid()})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if j.Submitter != "gpubox" || j.SubmitterPID != 0 {
		t.Fatalf("submitter %q pid %d: the coordinator must name the token's machine and drop the pid", j.Submitter, j.SubmitterPID)
	}
	done, err := cl.Wait(ctx, j.ID)
	if err != nil || done.State != model.StateDone {
		t.Fatalf("wait: %v %+v", err, done)
	}
	var logs strings.Builder
	if err := cl.StreamLogs(ctx, j.ID, &logs); err != nil {
		t.Fatalf("logs: %v", err)
	}
	if !strings.Contains(logs.String(), "from-gpubox") || !strings.Contains(logs.String(), "line-two") {
		t.Fatalf("logs: %q", logs.String())
	}

	long, err := cl.Submit(ctx, model.Job{Command: "echo started; sleep 30", Kind: "remote-sleep", Detached: true, Needs: model.Needs{Cores: 1, MemMB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if cur, _, _ := c.store.GetJob(long.ID); cur.State == model.StateRunning {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := cl.Cancel(ctx, long.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	end, err := cl.Wait(ctx, long.ID)
	if err != nil || end.State != model.StateCancelled {
		t.Fatalf("after cancel: %v %+v", err, end)
	}

	// Fleet administration stays at the coordinator.
	if _, _, err := cl.JoinCommand(ctx, JoinOptions{}); err == nil || !strings.Contains(err.Error(), "coordinator's machine only") {
		t.Fatalf("join-command from another machine: %v", err)
	}
	if err := cl.RemoveMachine(ctx, "gpubox"); err == nil {
		t.Fatal("another machine removed one")
	}
}

func TestTheClientAPIRefusesUnknownAndRevokedTokens(t *testing.T) {
	c, cfg := remoteFleet(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bad := cfg
	bad.Token = "tkj_unknown"
	if _, err := NewRemoteClient(bad).Status(ctx); err == nil || !strings.Contains(err.Error(), "refused this machine's token") {
		t.Fatalf("unknown token: %v", err)
	}
	// A join token nobody used yet isn't a machine: the request waits a
	// little for its worker, then says the worker hasn't connected.
	old := pendingTokenWait
	pendingTokenWait = 300 * time.Millisecond
	defer func() { pendingTokenWait = old }()
	unused, _ := c.tokens.mint()
	bad.Token = unused
	if _, err := NewRemoteClient(bad).Submit(ctx, model.Job{Command: "true"}); err == nil || !strings.Contains(err.Error(), "its worker hasn't connected to the coordinator yet") {
		t.Fatalf("an unused join token: %v", err)
	}
	// A wrong pin never sends the token.
	bad = cfg
	bad.Pin = "sha256//AAAA"
	if _, err := NewRemoteClient(bad).Status(ctx); err == nil || !Unreachable(err) {
		t.Fatalf("wrong pin: %v", err)
	}
	c.tokens.revoke("gpubox")
	if _, err := NewRemoteClient(cfg).Status(ctx); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("revoked token: %v", err)
	}
}

// Right after a join, the machine's CLI can ask before its worker has
// connected: the request waits for the worker and then goes through,
// rather than calling the new token unknown.
func TestTheClientAPIWaitsForAJustJoinedWorker(t *testing.T) {
	c, cfg := remoteFleet(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fresh, _ := c.tokens.mint()
	joined := cfg
	joined.Token, joined.Name = fresh, "newbox"
	go func() {
		time.Sleep(500 * time.Millisecond)
		_, _ = c.tokens.auth(fresh, link.Hello{Machine: "newbox"})
	}()
	if _, err := NewRemoteClient(joined).Status(ctx); err != nil {
		t.Fatalf("status right after the join: %v", err)
	}
}

func TestHereFromAnotherMachineIsPinnedToIt(t *testing.T) {
	c, cfg := remoteFleet(t)
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// The request can't say who it is: the token does.
	j, err := cl.Submit(ctx, model.Job{Command: "true", Here: true, Submitter: "build-mac", WorkDir: "/home/dev/Code/app", Detached: true})
	if err != nil {
		t.Fatal(err)
	}
	if j.Submitter != "gpubox" || !slices.Contains(j.Needs.Features, "on:gpubox") {
		t.Fatalf("a --here job from gpubox: submitter %q features %v", j.Submitter, j.Needs.Features)
	}
	// gpubox has no live worker here, so the job waits for it, never moving
	// to the coordinator's machine.
	time.Sleep(300 * time.Millisecond)
	st, err := cl.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, q := range st.Queued {
		if q.ID == j.ID {
			found = true
			if !strings.Contains(q.WaitReason, "runs here on gpubox") {
				t.Fatalf("wait reason %q", q.WaitReason)
			}
		}
	}
	if !found {
		got, _, _ := c.store.GetJob(j.ID)
		t.Fatalf("the --here job left the queue: %+v", got)
	}

	// Over the coordinator's own socket, --here is the coordinator's machine.
	local := model.Job{Here: true}
	if err := placeByNeeds(&local, "workstation"); err != nil || !slices.Equal(local.Needs.Features, []string{"on:workstation"}) {
		t.Fatalf("socket --here: %v %v", err, local.Needs.Features)
	}
	_ = c
}

func TestSnapshotsShipFromAnotherMachineAsBundles(t *testing.T) {
	// Git's automatic maintenance after a fetch runs detached and would
	// still be writing in the coordinator's repository when the test ends.
	t.Setenv("GIT_CONFIG_PARAMETERS", "'gc.auto=0' 'maintenance.auto=false'")
	c, cfg := remoteFleet(t)
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repo := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one"), 0o644)
	git("add", "-A")
	git("commit", "-qm", "one")
	first := git("rev-parse", "HEAD")
	id := gitship.RepoID(repo)
	bare := filepath.Join(c.stateDir, "repos", id+".git")
	has := func(ref, sha string) {
		t.Helper()
		out, err := exec.Command("git", "-C", bare, "rev-parse", ref).Output()
		if err != nil || strings.TrimSpace(string(out)) != sha {
			t.Fatalf("the coordinator's %s is %q (%v), want %s", ref, out, err, sha)
		}
	}

	if err := cl.PushSnapshot(ctx, repo, id, "refs/takt/snap-1", first); err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	has("refs/takt/snap-1", first)
	// The base branch at a commit the coordinator has: only a ref is set.
	if err := cl.PushSnapshot(ctx, repo, id, "refs/takt/snap-1-base", first); err != nil {
		t.Fatalf("base: %v", err)
	}
	has("refs/takt/snap-1-base", first)
	// A new commit goes as a bundle of what's new on top of what's there.
	_ = os.WriteFile(filepath.Join(repo, "b.txt"), []byte("two"), 0o644)
	snap, err := gitship.SnapshotCommit(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.PushSnapshot(ctx, repo, id, "refs/takt/snap-2", snap); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	has("refs/takt/snap-2", snap)
	// Nothing is left behind in the submitter's repository.
	if out := git("for-each-ref", "refs/takt/"); out != "" {
		t.Fatalf("left refs in the checkout: %s", out)
	}
	// A new worktree's first snapshot goes to the same store and bundles
	// only what is new on top of what the main checkout sent.
	wt := filepath.Join(t.TempDir(), "fix-pr-1")
	git("worktree", "add", "-q", "-b", "fix", wt, first)
	_ = os.WriteFile(filepath.Join(wt, "c.txt"), []byte("three"), 0o644)
	wtRoot, _ := gitship.RepoRoot(wt)
	if gitship.RepoID(wtRoot) != id {
		t.Fatalf("the worktree's id %s isn't its repository's %s", gitship.RepoID(wtRoot), id)
	}
	wsnap, err := gitship.SnapshotCommit(wtRoot)
	if err != nil {
		t.Fatal(err)
	}
	var excluded []string
	orig := writeBundle
	writeBundle = func(repoRoot, ref, sha string, known []string, w io.Writer) error {
		excluded = known
		return orig(repoRoot, ref, sha, known, w)
	}
	err = cl.PushSnapshot(ctx, wtRoot, id, "refs/takt/snap-3", wsnap)
	writeBundle = orig
	if err != nil {
		t.Fatalf("worktree snapshot: %v", err)
	}
	has("refs/takt/snap-3", wsnap)
	if !slices.Contains(excluded, first) {
		t.Fatalf("the worktree's bundle left out %v, not the main checkout's %s", excluded, first)
	}
	// Names from the network stay inside the repos directory and refs/takt.
	if err := cl.PushSnapshot(ctx, repo, "../evil", "refs/takt/x", first); err == nil {
		t.Fatal("a repository id escaped the repos directory")
	}
	if err := cl.PushSnapshot(ctx, repo, id, "refs/heads/main", first); err == nil {
		t.Fatal("a snapshot ref left refs/takt")
	}
}

// A snapshot bundle goes to the coordinator as git writes it, never held
// whole in the submitter's memory (an agent's session, where a big
// repository's bundle filled it), and one git breaks off part way leaves
// nothing behind at the coordinator.
func TestASnapshotBundleStreamsAndABrokenOneIsDiscarded(t *testing.T) {
	t.Setenv("GIT_CONFIG_PARAMETERS", "'gc.auto=0' 'maintenance.auto=false'")
	c, cfg := remoteFleet(t)
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "one"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	out, _ := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	sha := strings.TrimSpace(string(out))
	id := gitship.RepoID(repo)
	uploads := func() []string {
		m, _ := filepath.Glob(filepath.Join(c.stateDir, "repos", "upload-*.bundle"))
		return m
	}
	orig := writeBundle
	t.Cleanup(func() { writeBundle = orig })
	writeBundle = func(_, _, _ string, _ []string, w io.Writer) error {
		if _, err := w.Write([]byte("# v2 git bundle\n")); err != nil {
			return err
		}
		// The coordinator is writing the start to disk while git still runs.
		for range 500 {
			if u := uploads(); len(u) > 0 {
				if st, err := os.Stat(u[0]); err == nil && st.Size() > 0 {
					return errors.New("git died part way")
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		return errors.New("the coordinator never saw the bundle's start: it isn't streamed")
	}
	err := cl.PushSnapshot(ctx, repo, id, "refs/takt/snap-1", sha)
	if err == nil || !strings.Contains(err.Error(), "git died part way") {
		t.Fatalf("got %v, want git's error", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(uploads()) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if u := uploads(); len(u) > 0 {
		t.Fatalf("the coordinator kept a partial bundle: %v", u)
	}
	if out, err := exec.Command("git", "-C", filepath.Join(c.stateDir, "repos", id+".git"), "rev-parse", "--verify", "--quiet", "refs/takt/snap-1").Output(); err == nil {
		t.Fatalf("the coordinator took a partial bundle: %s", out)
	}
}

// Pushes of one repository from one machine take turns, and the next asks
// what the coordinator has only once the one before it is done: it then
// usually finds its commits there and packs nothing.
func TestPushesOfOneRepositoryTakeTurns(t *testing.T) {
	t.Setenv("GIT_CONFIG_PARAMETERS", "'gc.auto=0' 'maintenance.auto=false'")
	c, cfg := remoteFleet(t)
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	locks := t.TempDir()
	origDir := snapshotLockDir
	snapshotLockDir = func() string { return locks }
	t.Cleanup(func() { snapshotLockDir = origDir })
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "one"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	out, _ := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	sha := strings.TrimSpace(string(out))
	id := gitship.RepoID(repo)
	bundled := make(chan struct{}, 1)
	orig := writeBundle
	writeBundle = func(repoRoot, ref, sha string, known []string, w io.Writer) error {
		bundled <- struct{}{}
		return orig(repoRoot, ref, sha, known, w)
	}
	t.Cleanup(func() { writeBundle = orig })

	// Another takt run of the repository is pushing.
	unlock, err := filelock.Lock(filepath.Join(locks, id+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cl.PushSnapshot(ctx, repo, id, "refs/takt/snap-2", sha) }()
	select {
	case err := <-done:
		t.Fatalf("pushed while another push held the repository: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	// What that push sent, the coordinator now has.
	if err := gitship.PushSnapshot(repo, filepath.Join(c.stateDir, "repos", id+".git"), "refs/takt/snap-1", sha); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("the waiting push: %v", err)
	}
	select {
	case <-bundled:
		t.Fatal("the waiting push bundled commits the coordinator had by then")
	default:
	}
	if out, err := exec.Command("git", "-C", filepath.Join(c.stateDir, "repos", id+".git"), "rev-parse", "refs/takt/snap-2").Output(); err != nil || strings.TrimSpace(string(out)) != sha {
		t.Fatalf("the coordinator's snap-2 is %q (%v)", out, err)
	}
}

func TestADroppedWaitFromAnotherMachineDoesntCancelItsQueuedJob(t *testing.T) {
	c, cfg := remoteFleet(t)
	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A --here job for gpubox, whose worker isn't connected: it stays queued.
	j, err := cl.Submit(ctx, model.Job{Command: "true", Here: true, WorkDir: "/srv/app"})
	if err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithTimeout(ctx, 200*time.Millisecond)
	_, _ = cl.Wait(wctx, j.ID)
	wcancel()
	time.Sleep(300 * time.Millisecond)
	if got, _, _ := c.store.GetJob(j.ID); got.State != model.StateQueued {
		t.Fatalf("a network blip cancelled the job: %+v", got)
	}
	c.mu.Lock()
	n := len(c.waiters[j.ID])
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d waiters left behind by a wait that ended", n)
	}
}

func TestAMachineThatNeverJoinedSaysSo(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("TAKT_STATE_DIR", "")
	cl := NewClient("")
	if _, err := cl.Status(context.Background()); !errors.Is(err, ErrNotJoined) {
		t.Fatalf("got %v", err)
	}
	if err := cl.PushSnapshot(context.Background(), home, "x", "refs/takt/x", "0"); !errors.Is(err, ErrNotJoined) {
		t.Fatalf("got %v", err)
	}
	// Joined: the worker's config makes it a remote client.
	config, _ := os.UserConfigDir() // where the worker keeps its config
	_ = os.MkdirAll(filepath.Join(config, "takt"), 0o700)
	_ = os.WriteFile(filepath.Join(config, "takt", "worker.json"), []byte(`{"url":"https://workstation.local:7743","token":"tkj_x","pin":"sha256//x","name":"gpubox"}`), 0o600)
	if !NewClient("").Remote() {
		t.Fatal("a joined machine didn't use HTTPS")
	}
	// The coordinator's own machine keeps its socket.
	_ = os.MkdirAll(DefaultStateDir(), 0o700)
	_ = os.WriteFile(filepath.Join(DefaultStateDir(), "takt.db"), nil, 0o600)
	_ = os.MkdirAll(filepath.Dir(SocketPath(DefaultStateDir())), 0o700)
	_ = os.WriteFile(SocketPath(DefaultStateDir()), nil, 0o600)
	if NewClient("").Remote() {
		t.Fatal("the coordinator's machine went over HTTPS")
	}
}

// A machine that once ran a fleet of its own keeps that fleet's database
// after joining another machine's: with no coordinator socket there, its
// CLI reaches the fleet it joined, instead of failing on the missing socket
// and running jobs outside the fleet.
func TestAStaleCoordinatorDatabaseDoesNotHideTheFleet(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("TAKT_STATE_DIR", "")
	_ = os.MkdirAll(DefaultStateDir(), 0o700)
	_ = os.WriteFile(filepath.Join(DefaultStateDir(), "takt.db"), nil, 0o600)
	config, _ := os.UserConfigDir()
	_ = os.MkdirAll(filepath.Join(config, "takt"), 0o700)
	join := func(url string) {
		_ = os.WriteFile(filepath.Join(config, "takt", "worker.json"), []byte(`{"url":"`+url+`","token":"tkj_x","pin":"sha256//x","name":"box"}`), 0o600)
	}
	join("https://workstation.local:7743")
	if !NewClient("").Remote() {
		t.Fatal("a joined machine with an old coordinator database dialed the missing socket")
	}
	join("https://127.0.0.1:7743") // the coordinator's own worker
	if NewClient("").Remote() {
		t.Fatal("the coordinator's machine went over HTTPS while its coordinator is down")
	}
	join("https://workstation.local:7743")
	_ = os.MkdirAll(filepath.Dir(SocketPath(DefaultStateDir())), 0o700)
	_ = os.WriteFile(SocketPath(DefaultStateDir()), nil, 0o600) // a coordinator runs here
	if NewClient("").Remote() {
		t.Fatal("a machine with a coordinator socket went over HTTPS")
	}
}
