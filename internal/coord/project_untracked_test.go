package coord

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"takt.now/takt/internal/model"
)

// ruby-llm's case: takt.toml deleted and staged, a new takt.yml with
// windows: written but not added. The job must carry its setup all the
// same: takt.yml is read from the working tree, as the snapshot ships
// uncommitted changes.
func TestShipProjectReadsAnUntrackedTaktYML(t *testing.T) {
	dir := gitRepo(t, map[string]string{"Gemfile": "source 'https://rubygems.org'\n", "takt.toml": "[prepare]\ncommand = \"bundle install\"\n"})
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("rm", "-q", "takt.toml")
	if err := os.WriteFile(filepath.Join(dir, "takt.yml"), []byte("windows:\n  setup: |\n    winget install ruby\n  env:\n    A: '1'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := model.Job{Command: "bundle exec rspec", WorkDir: dir, Needs: model.Needs{Features: []string{"windows"}}}
	if _, err := ShipProject(context.Background(), NewClient(t.TempDir()), nil, &j); err != nil {
		t.Fatal(err)
	}
	if j.WindowsSetup != "winget install ruby" || len(j.WindowsEnv) != 1 || j.SnapshotRef == "" {
		t.Fatalf("setup %q env %v snapshot %q", j.WindowsSetup, j.WindowsEnv, j.SnapshotRef)
	}
}
