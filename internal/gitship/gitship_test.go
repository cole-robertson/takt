package gitship

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotShipsUncommittedButNotIgnoredFiles(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	bare := filepath.Join(tmp, "bare.git")
	cache := filepath.Join(tmp, "worker-cache")

	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	run("init", "-q")
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("ignored.txt\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v1\n"), 0o644)
	run("add", ".gitignore", "app.txt")
	run("commit", "-q", "--no-gpg-sign", "-m", "initial")

	// Uncommitted tracked edit + untracked code file + gitignored file (must NOT travel).
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v2-dirty\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "new.txt"), []byte("hello\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "ignored.txt"), []byte("do-not-ship\n"), 0o644)

	snap, err := SnapshotCommit(repo)
	if err != nil {
		t.Fatalf("SnapshotCommit: %v", err)
	}
	if err := PushSnapshot(repo, bare, "refs/takt/job-1", snap); err != nil {
		t.Fatalf("PushSnapshot: %v", err)
	}

	workDir, err := WorkerCheckout(cache, "myrepo", bare, "refs/takt/job-1", "job-1")
	if err != nil {
		t.Fatalf("WorkerCheckout: %v", err)
	}
	gotApp, _ := os.ReadFile(filepath.Join(workDir, "app.txt"))
	if string(gotApp) != "v2-dirty\n" {
		t.Fatalf("expected dirty tracked edit, got %q", string(gotApp))
	}
	gotNew, _ := os.ReadFile(filepath.Join(workDir, "new.txt"))
	if string(gotNew) != "hello\n" {
		t.Fatalf("expected untracked non-ignored file, got %q", string(gotNew))
	}
	if _, err := os.Stat(filepath.Join(workDir, "ignored.txt")); !os.IsNotExist(err) {
		t.Fatalf("gitignored file must not travel in git snapshot")
	}

}

func TestPushSnapshotSkipsHooks(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	bare := filepath.Join(tmp, "bare.git")
	cache := filepath.Join(tmp, "worker-cache")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	run("init", "-q")
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v1\n"), 0o644)
	run("add", "app.txt")
	run("commit", "-q", "--no-gpg-sign", "-m", "initial")

	// Install a failing pre-push hook to ensure PushSnapshot uses --no-verify.
	hookPath := filepath.Join(repo, ".git", "hooks", "pre-push")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	snap, err := SnapshotCommit(repo)
	if err != nil {
		t.Fatalf("SnapshotCommit: %v", err)
	}
	if err := PushSnapshot(repo, bare, "refs/takt/job-2", snap); err != nil {
		t.Fatalf("PushSnapshot must bypass pre-push hooks: %v", err)
	}

	if _, err := WorkerCheckout(cache, "hookrepo", bare, "refs/takt/job-2", "job-2"); err != nil {
		t.Fatalf("WorkerCheckout: %v", err)
	}
}

func TestWorkerCloneKeepsGitStateOutOfTheMirror(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	bare := filepath.Join(root, "bare.git")
	cache := filepath.Join(root, "cache")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	_ = os.MkdirAll(repo, 0o755)
	git(repo, "init", "-q")
	_ = os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v1\n"), 0o644)
	git(repo, "add", "-A")
	git(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "v1")
	snap, err := SnapshotCommit(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := PushSnapshot(repo, bare, "refs/takt/job-1", snap); err != nil {
		t.Fatal(err)
	}
	workDir, objects, err := WorkerClone(cache, "r", bare, "refs/takt/job-1", "job-1")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(workDir, "app.txt")); string(got) != "v1\n" {
		t.Fatalf("checkout: %q", got)
	}
	if st, err := os.Stat(filepath.Join(workDir, ".git")); err != nil || !st.IsDir() {
		t.Fatal("checkout has no .git of its own")
	}
	// What a container does in it stays in it.
	_ = os.WriteFile(filepath.Join(workDir, ".git", "hooks", "post-checkout"), []byte("#!/bin/sh\nexit 2\n"), 0o755)
	git(workDir, "config", "filter.lfs.required", "true")
	git(workDir, "update-ref", "refs/remotes/origin/main", "HEAD")
	mirror := filepath.Join(cache, "mirrors", "r.git")
	if _, err := os.Stat(filepath.Join(mirror, "hooks", "post-checkout")); err == nil {
		t.Fatal("hook reached the mirror")
	}
	if out, _ := exec.Command("git", "config", "--file", filepath.Join(mirror, "config"), "--get", "filter.lfs.required").Output(); len(out) > 0 {
		t.Fatal("config reached the mirror")
	}
	if objects != filepath.Join(mirror, "objects") {
		t.Fatalf("objects %s", objects)
	}
	// A second job checks out again cleanly.
	if _, _, err := WorkerClone(cache, "r", bare, "refs/takt/job-1", "job-2"); err != nil {
		t.Fatal(err)
	}
}

// A fresh git init with no commits is how a new project starts: its jobs
// must still ship to other machines rather than fall back to --here.
func TestSnapshotOfARepositoryWithNoCommits(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	bare := filepath.Join(tmp, "bare.git")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("ignored.txt\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "takt.yml"), []byte("image: alpine:3.20\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "ignored.txt"), []byte("no\n"), 0o644)

	snap, err := SnapshotCommit(repo)
	if err != nil {
		t.Fatalf("SnapshotCommit: %v", err)
	}
	if err := PushSnapshot(repo, bare, "refs/takt/job-1", snap); err != nil {
		t.Fatalf("PushSnapshot: %v", err)
	}
	workDir, err := WorkerCheckout(filepath.Join(tmp, "cache"), "fresh", bare, "refs/takt/job-1", "job-1")
	if err != nil {
		t.Fatalf("WorkerCheckout: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(workDir, "takt.yml")); string(got) != "image: alpine:3.20\n" {
		t.Fatalf("takt.yml didn't travel: %q", got)
	}
	if _, err := os.Stat(filepath.Join(workDir, "ignored.txt")); !os.IsNotExist(err) {
		t.Fatal("a gitignored file travelled")
	}
	if out, _ := exec.Command("git", "-C", repo, "status", "--porcelain").Output(); !strings.Contains(string(out), "?? takt.yml") {
		t.Fatalf("the snapshot touched the index: %q", out)
	}
}

// A shallow clone (git clone --depth 1, as CI and cloud machines make)
// couldn't be shipped: "shallow update not allowed". Its snapshot is the
// working tree alone, which pushes to the coordinator and bundles from
// another machine, and the same tree makes the same commit.
func TestAShallowCloneShips(t *testing.T) {
	tmp := t.TempDir()
	origin := filepath.Join(tmp, "origin")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	_ = os.MkdirAll(origin, 0o755)
	git(origin, "init", "-q")
	for i, v := range []string{"v1", "v2", "v3"} {
		_ = os.WriteFile(filepath.Join(origin, "app.txt"), []byte(v+"\n"), 0o644)
		git(origin, "add", "app.txt")
		git(origin, "commit", "-q", "--no-gpg-sign", "-m", "commit "+string(rune('1'+i)))
	}
	clone := filepath.Join(tmp, "clone")
	git(tmp, "clone", "-q", "--depth", "1", "file://"+origin, clone)
	if !Shallow(clone) || Shallow(origin) {
		t.Fatal("shallow misread")
	}
	_ = os.WriteFile(filepath.Join(clone, "new.txt"), []byte("dirty\n"), 0o644)

	sha, err := SnapshotCommit(clone)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := SnapshotCommit(clone); again != sha {
		t.Fatalf("the same tree made another commit: %s, %s", sha, again)
	}
	if parents := git(clone, "rev-list", "--parents", "-n", "1", sha); strings.Contains(parents, " ") {
		t.Fatalf("the snapshot has a parent: %s", parents)
	}
	// On the coordinator's machine: a push into its bare repository.
	bare := filepath.Join(tmp, "coord.git")
	if err := PushSnapshot(clone, bare, "refs/takt/snap-1", sha); err != nil {
		t.Fatalf("push from a shallow clone: %v", err)
	}
	if got := git(bare, "show", sha+":new.txt"); got != "dirty" {
		t.Fatalf("shipped new.txt %q", got)
	}
	// From another machine: a bundle the coordinator takes.
	var b strings.Builder
	empty, err := BundleSnapshot(clone, "refs/takt/snap-2", sha, nil, &b)
	if err != nil || empty {
		t.Fatalf("bundle from a shallow clone: empty=%v %v", empty, err)
	}
	path := filepath.Join(tmp, "snap.bundle")
	_ = os.WriteFile(path, []byte(b.String()), 0o644)
	if err := ReceiveBundle(filepath.Join(tmp, "other.git"), path); err != nil {
		t.Fatalf("receive: %v", err)
	}
}

// The bundle's git packs with bounded memory: one delta thread and small
// windows and caches, whatever the person's own config says, since it runs
// in their agent's session.
func TestBundlesPackWithBoundedMemory(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "pack.threads", "0")
	git("config", "pack.windowMemory", "0")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644)
	git("add", "a.txt")
	git("commit", "-qm", "one")
	sha := git("rev-parse", "HEAD")
	trace := filepath.Join(t.TempDir(), "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	t.Setenv("GIT_TRACE2_CONFIG_PARAMS", "pack.threads,pack.windowMemory,core.packedGitLimit")
	var b strings.Builder
	if err := WriteBundle(repo, "refs/takt/snap-1", sha, nil, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.String(), "# v2 git bundle") {
		t.Fatalf("not a bundle: %.40q", b.String())
	}
	got, _ := os.ReadFile(trace)
	for _, want := range []string{`"param":"pack.threads","value":"1"`, `"param":"pack.windowMemory","value":"64m"`, `"param":"core.packedGitLimit","value":"128m"`} {
		if !strings.Contains(strings.ToLower(string(got)), strings.ToLower(want)) {
			t.Fatalf("git packed without %s", want)
		}
	}
}

// A retry checks its code out into the folder its first attempt used. Files
// that attempt left and the worker can't remove (a container's root wrote
// them) must not block the checkout, as untracked files the new commit
// tracks did ("would be overwritten by checkout"), nor leak into the retry.
func TestARetryChecksOutOverLeftoversItCannotRemove(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	bare := filepath.Join(root, "bare.git")
	cache := filepath.Join(root, "cache")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_ = os.MkdirAll(filepath.Join(repo, "cassettes"), 0o755)
	git(repo, "init", "-q")
	_ = os.WriteFile(filepath.Join(repo, "cassettes", "a.yml"), []byte("recorded\n"), 0o644)
	git(repo, "add", "-A")
	git(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "v1")
	snap, err := SnapshotCommit(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := PushSnapshot(repo, bare, "refs/takt/job-1", snap); err != nil {
		t.Fatal(err)
	}
	workDir := JobRoot(cache, "r", "job-1")
	// The first attempt's leftovers: a file the next commit tracks, and one
	// it doesn't, in a folder the worker can't empty.
	_ = os.MkdirAll(filepath.Join(workDir, "cassettes"), 0o755)
	_ = os.WriteFile(filepath.Join(workDir, "cassettes", "a.yml"), []byte("half written\n"), 0o644)
	_ = os.WriteFile(filepath.Join(workDir, "stray.log"), []byte("x\n"), 0o644)
	orig := RemoveTree
	t.Cleanup(func() { RemoveTree = orig })
	RemoveTree = func(p string) error {
		if p == workDir {
			return os.ErrPermission // as for files a container's root wrote
		}
		return os.RemoveAll(p)
	}
	if _, _, err := WorkerClone(cache, "r", bare, "refs/takt/job-1", "job-1"); err != nil {
		t.Fatalf("retry checkout: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(workDir, "cassettes", "a.yml")); string(got) != "recorded\n" {
		t.Fatalf("checkout has %q", got)
	}
	if _, err := os.Stat(filepath.Join(workDir, "stray.log")); err == nil {
		t.Fatal("the first attempt's file leaked into the retry")
	}
}
