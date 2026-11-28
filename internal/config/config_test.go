package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAndResolveSecretsAndHash(t *testing.T) {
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
prepare = "bundle check || bundle install"
prepare_inputs = ["Gemfile.lock"]
services = ["postgres", "chrome"]

[secrets]
RAILS_MASTER_KEY = { from_file = "config/master.key" }
API_TOKEN = { from_env = "TEST_TAKT_API_TOKEN" }

[land]
branch = "main"
signoff = true

[[ci.halves]]
name = "rest"
command = "CI_PART=rest bin/ci"
cores = 8
mem = "8G"
services = ["postgres"]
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
	h1, err := cfg.PrepareInputsHash(root)
	if err != nil || len(h1) != 16 {
		t.Fatalf("PrepareInputsHash: %q err=%v", h1, err)
	}
	sec, err := cfg.ResolveSecrets(root)
	if err != nil {
		t.Fatalf("ResolveSecrets: %v", err)
	}
	if sec["RAILS_MASTER_KEY"] != "super-secret-master-key" || sec["API_TOKEN"] != "tok-123" {
		t.Fatalf("unexpected secrets: %+v", sec)
	}
	if len(cfg.CI.Halves) != 1 || cfg.CI.Halves[0].Name != "rest" {
		t.Fatalf("unexpected CI halves: %+v", cfg.CI.Halves)
	}
}

func TestUnknownKeyRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "takt.toml")
	if err := os.WriteFile(path, []byte("ship_ignored = ['.env']\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatalf("expected unknown key ship_ignored to be rejected")
	}
}
