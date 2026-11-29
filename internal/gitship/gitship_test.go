package gitship

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitBothWaysSnapshotShipAndPull(t *testing.T) {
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

	// Simulate job editing a code file and writing a gitignored file (must NOT come back in git).
	_ = os.WriteFile(filepath.Join(workDir, "generated.txt"), []byte("from-worker\n"), 0o644)
	_ = os.WriteFile(filepath.Join(workDir, "ignored.txt"), []byte("worker-ignored\n"), 0o644)

	resSHA, err := WorkerCommitResult(workDir, bare, "refs/takt/job-1-result")
	if err != nil || resSHA == "" {
		t.Fatalf("WorkerCommitResult: sha=%q err=%v", resSHA, err)
	}

	if err := PullResult(repo, bare, "refs/takt/job-1-result"); err != nil {
		t.Fatalf("PullResult: %v", err)
	}
	gotGen, err := os.ReadFile(filepath.Join(repo, "generated.txt"))
	if err != nil || strings.TrimSpace(string(gotGen)) != "from-worker" {
		t.Fatalf("expected pulled generated.txt, got %q err=%v", string(gotGen), err)
	}
}

func TestPushSnapshotSkipsHooksAndResultIgnoresPrepareBaseline(t *testing.T) {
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

	workDir, err := WorkerCheckout(cache, "hookrepo", bare, "refs/takt/job-2", "job-2")
	if err != nil {
		t.Fatalf("WorkerCheckout: %v", err)
	}
	// Simulate [prepare] leaving an untracked build output, then a read-only job changing nothing.
	_ = os.WriteFile(filepath.Join(workDir, "build-bin"), []byte("binary\n"), 0o755)
	baseline := WorktreeStatus(workDir)
	resSHA, err := WorkerCommitResultSince(workDir, bare, "refs/takt/job-2-result", baseline)
	if err != nil {
		t.Fatalf("WorkerCommitResultSince: %v", err)
	}
	if resSHA != "" {
		t.Fatalf("expected empty result commit when job made no changes beyond [prepare], got %s", resSHA)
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
