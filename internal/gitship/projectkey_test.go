package gitship

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectKeySameAcrossWorktrees(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "myproj")
	run := func(d string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	run(filepath.Dir(dir), "init", "-q", dir)
	run(dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "root")
	wt := filepath.Join(t.TempDir(), "agent-wt")
	run(dir, "worktree", "add", "-q", "--detach", wt)
	a, b := ProjectKey(dir), ProjectKey(wt)
	if a != b || !strings.HasPrefix(a, "myproj-") {
		t.Fatalf("keys differ: %s vs %s", a, b)
	}
	// A worktree in a folder of any name is its repository's project.
	if p := ProjectName(wt); p != "myproj" {
		t.Fatalf("a worktree's project: %q", p)
	}
	if p := ProjectName(t.TempDir() + "/plain"); p != "plain" {
		t.Fatalf("outside git: %q", p)
	}
}

// A linked worktree goes by its main checkout's RepoID, so its snapshots go
// to the same store and ship only what its siblings haven't sent. A main
// checkout keeps the ID it always had (its folder's path), so stores made
// before keep serving it.
func TestWorktreesShareTheirRepositorysRepoID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "myproj")
	run := func(d string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	run(filepath.Dir(dir), "init", "-q", dir)
	run(dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "root")
	wt := filepath.Join(t.TempDir(), "fix-pr-1")
	run(dir, "worktree", "add", "-q", "--detach", wt)
	main, err := RepoRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	linked, err := RepoRoot(wt)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(main))
	if id := RepoID(main); id != "myproj-"+hex.EncodeToString(sum[:])[:8] {
		t.Fatalf("the main checkout's id changed: %s", id)
	}
	if a, b := RepoID(main), RepoID(linked); a != b {
		t.Fatalf("a worktree has an id of its own: %s vs %s", b, a)
	}
	// A clone is a repository of its own.
	clone := filepath.Join(t.TempDir(), "myproj")
	run(filepath.Dir(clone), "clone", "-q", dir, clone)
	if c, _ := RepoRoot(clone); RepoID(c) == RepoID(main) {
		t.Fatal("a clone shares its origin's id")
	}
	// A bare repository's worktrees share its id, named without .git.
	bare := filepath.Join(t.TempDir(), "lib.git")
	run(filepath.Dir(bare), "clone", "-q", "--bare", dir, bare)
	w1, w2 := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	run(bare, "worktree", "add", "-q", "--detach", w1)
	run(bare, "worktree", "add", "-q", "--detach", w2)
	r1, _ := RepoRoot(w1)
	r2, _ := RepoRoot(w2)
	if a, b := RepoID(r1), RepoID(r2); a != b || !strings.HasPrefix(a, "lib-") {
		t.Fatalf("a bare repository's worktrees: %s vs %s", a, b)
	}
}
