package coord

import (
	"os"
	"os/exec"
	"path/filepath"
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
		{"takt.toml host setup keeps the host", map[string]string{"Dockerfile": "FROM alpine\n", "takt.toml": "requires = [\"cargo\"]\n"}, nil, false, false},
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
