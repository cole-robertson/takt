package coord

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"takt.now/takt/internal/gitship"
	"testing"

	"takt.now/takt/internal/model"
)

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestShipProjectPicksContainerOrHost(t *testing.T) {
	state := t.TempDir()
	cases := []struct {
		name      string
		files     map[string]string
		features  []string
		host      bool
		container bool
	}{
		{"root Dockerfile", map[string]string{"Dockerfile": "FROM alpine\n"}, nil, false, true},
		{"no image", map[string]string{"README": "x"}, nil, false, false},
		{"darwin stays on the host", map[string]string{"Dockerfile": "FROM alpine\n"}, []string{"darwin"}, false, false},
		{"--host", map[string]string{"Dockerfile": "FROM alpine\n"}, nil, true, false},
		{"takt.toml requires doesn't keep the host", map[string]string{"Dockerfile": "FROM alpine\n", "takt.toml": "requires = [\"cargo\"]\n"}, nil, false, true},
		{"[prepare] runs in the image", map[string]string{"Dockerfile": "FROM alpine\n", "takt.toml": "[prepare]\ncommand = \"bundle install\"\n"}, nil, false, true},
		{"takt.toml dockerfile line wins", map[string]string{"ci.Dockerfile": "FROM alpine\n", "takt.toml": "dockerfile = \"ci.Dockerfile\"\nrequires = [\"cargo\"]\n"}, nil, false, true},
		{"devcontainer wins", map[string]string{".devcontainer/devcontainer.json": `{"image": "alpine"}`, "takt.toml": "[prepare]\ncommand = \"x\"\n"}, nil, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := gitRepo(t, tc.files)
			j := model.Job{Command: "cargo test", WorkDir: dir, Needs: model.Needs{Features: tc.features}}
			if _, err := ShipProject(state, nil, &j, tc.host); err != nil {
				t.Fatal(err)
			}
			if j.SnapshotRef == "" {
				t.Fatal("not shipped")
			}
			if got := j.Container != nil; got != tc.container {
				t.Fatalf("container=%v want %v (%+v)", got, tc.container, j.Container)
			}
			if tc.container && len(j.Needs.RequiredTools) > 0 {
				t.Fatalf("container job still requires host tools %v", j.Needs.RequiredTools)
			}
			if !tc.container && !hasAny(j.Needs.RequiredTools, "cargo") {
				t.Fatalf("host job lost its tool check: %v", j.Needs.RequiredTools)
			}
		})
	}
}

func TestPrepareGoesIntoTheImageJob(t *testing.T) {
	dir := gitRepo(t, map[string]string{"Dockerfile": "FROM alpine\n", "takt.toml": "[prepare]\ncommand = \"bundle install\"\n"})
	j := model.Job{Command: "bundle exec rspec", WorkDir: dir}
	if _, err := ShipProject(t.TempDir(), nil, &j, false); err != nil {
		t.Fatal(err)
	}
	if j.Container == nil || j.PrepareCmd != "bundle install" {
		t.Fatalf("container=%v prepare=%q", j.Container != nil, j.PrepareCmd)
	}
}

func TestTheDefaultBranchShipsWithTheSnapshot(t *testing.T) {
	dir := gitRepo(t, map[string]string{"README": "x"})
	git := func(d string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin := filepath.Join(t.TempDir(), "origin.git")
	git(dir, "init", "-q", "--bare", origin)
	git(dir, "branch", "-M", "main")
	git(dir, "remote", "add", "origin", origin)
	git(dir, "push", "-q", "origin", "main")
	git(dir, "fetch", "-q", "origin")
	git(dir, "remote", "set-head", "origin", "main")
	mainSHA := git(dir, "rev-parse", "origin/main")
	_ = os.WriteFile(filepath.Join(dir, "work.txt"), []byte("uncommitted"), 0o644)

	state := t.TempDir()
	j := model.Job{ID: "j1", Command: "true", WorkDir: dir}
	if _, err := ShipProject(state, nil, &j, true); err != nil {
		t.Fatal(err)
	}
	if j.BaseBranch != "main" || j.BaseRef == "" {
		t.Fatalf("base %q %q", j.BaseBranch, j.BaseRef)
	}
	bare := filepath.Join(state, "repos", j.RepoID+".git")
	cache := t.TempDir()
	work, _, err := gitship.WorkerClone(cache, j.RepoID, bare, j.SnapshotRef, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := gitship.SetBase(cache, j.RepoID, bare, j.BaseRef, j.BaseBranch, work); err != nil {
		t.Fatal(err)
	}
	if got := git(work, "rev-parse", "origin/main"); got != mainSHA {
		t.Fatalf("origin/main is %s, want %s", got, mainSHA)
	}
	if got := git(work, "rev-parse", "--abbrev-ref", "origin/HEAD"); got != "origin/main" {
		t.Fatalf("origin/HEAD -> %s", got)
	}
}
