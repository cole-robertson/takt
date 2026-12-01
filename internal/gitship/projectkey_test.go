package gitship

import (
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
