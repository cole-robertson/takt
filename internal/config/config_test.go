package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAndResolveSecrets(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Gemfile.lock"), []byte("rails 8.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config", "master.key"), []byte("super-secret-master-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tomlContent := `
[prepare]
command = "bin/setup --skip-server"
inputs  = ["Gemfile.lock"]

[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }
API_TOKEN = { from_env = "TEST_TAKT_API_TOKEN" }
`
	if err := os.WriteFile(filepath.Join(dir, "takt.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TEST_TAKT_API_TOKEN", "tok-123")
	cfg, root, err := FindAndLoad(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatalf("FindAndLoad: %v", err)
	}
	if root != dir || cfg == nil {
		t.Fatalf("unexpected root=%q cfg=%v", root, cfg)
	}
	if cfg.Prepare.Command != "bin/setup --skip-server" || len(cfg.Unknown) != 0 {
		t.Fatalf("prepare %q, unknown %v", cfg.Prepare.Command, cfg.Unknown)
	}
	sec, err := cfg.ResolveSecrets(root)
	if err != nil {
		t.Fatalf("ResolveSecrets: %v", err)
	}
	if sec["RAILS_MASTER_KEY"] != "super-secret-master-key" || sec["API_TOKEN"] != "tok-123" {
		t.Fatalf("unexpected secrets: %+v", sec)
	}
}

// A takt.toml with keys Takt doesn't read still loads: keys that described
// host jobs are ignored quietly, anything else is named so the submitter
// can say so. Neither fails a job.
func TestUnknownAndRetiredKeysNeverFail(t *testing.T) {
	dir := t.TempDir()
	for body, unknown := range map[string]string{
		"requires = ['mutool']\n[prepare]\ncommand = 'x'\ninputs = ['Gemfile.lock']\nrequires = ['vips']\n": "",
		"ship_ignored = ['.env']\n":     "ship_ignored",
		"[services]\npostgres = '17'\n": "services.postgres",
	} {
		path := filepath.Join(dir, "takt.toml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if got := strings.Join(cfg.Unknown, ","); got != unknown {
			t.Fatalf("%q: unknown %q, want %q", body, got, unknown)
		}
	}
}

func TestResolveSecretsFallsBackToMainWorktree(t *testing.T) {
	tmp := t.TempDir()
	mainRepo := filepath.Join(tmp, "main")
	wtRepo := filepath.Join(tmp, "wt")
	if err := os.MkdirAll(filepath.Join(mainRepo, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	run(mainRepo, "init", "-q")
	_ = os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte("config/master.key\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mainRepo, "takt.toml"), []byte("[secrets]\nRAILS_MASTER_KEY = { from_file = \"config/master.key\" }\n"), 0o644)
	run(mainRepo, "add", ".gitignore", "takt.toml")
	run(mainRepo, "commit", "-q", "--no-gpg-sign", "-m", "init")
	// Secret lives only in main checkout, not in the linked worktree.
	_ = os.WriteFile(filepath.Join(mainRepo, "config", "master.key"), []byte("main-secret-123\n"), 0o600)
	run(mainRepo, "worktree", "add", "-q", "-b", "wt-branch", wtRepo)

	cfg, root, err := FindAndLoad(wtRepo)
	if err != nil {
		t.Fatalf("FindAndLoad: %v", err)
	}
	sec, err := cfg.ResolveSecrets(root)
	if err != nil {
		t.Fatalf("ResolveSecrets from linked worktree: %v", err)
	}
	if sec["RAILS_MASTER_KEY"] != "main-secret-123" {
		t.Fatalf("expected main-secret-123, got %q", sec["RAILS_MASTER_KEY"])
	}
}
