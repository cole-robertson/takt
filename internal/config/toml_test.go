package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

const oldTOML = `dockerfile = "ci/Dockerfile"
requires = ["ruby"]
colour = "red"
[prepare]
command = "bin/setup"
inputs = ["Gemfile.lock"]
[secrets]
SIGNING_SECRET = {}
RAILS_MASTER_KEY = { from_file = "config/master.key" }
API = { from_env = "MY_API" }
`

// A project with only takt.toml keeps its image, prepare and secrets, and
// every submit says how to move over.
func TestTakTOMLIsStillRead(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "ci"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "ci", "Dockerfile"), []byte("FROM alpine\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "takt.toml"), []byte(oldTOML), 0o644)
	cfg, root, err := FindAndLoad(dir)
	if err != nil || root != dir {
		t.Fatal(err, root)
	}
	if cfg.Dockerfile != "ci/Dockerfile" || cfg.Prepare.Command != "bin/setup" {
		t.Fatalf("%+v", cfg)
	}
	want := map[string]SecretSource{"SIGNING_SECRET": {FromEnv: "SIGNING_SECRET"}, "RAILS_MASTER_KEY": {FromFile: "config/master.key"}, "API": {FromEnv: "MY_API"}}
	if !reflect.DeepEqual(cfg.Secrets, want) {
		t.Fatalf("secrets %+v", cfg.Secrets)
	}
	if !slices.Contains(cfg.Warnings, TOMLNote) || !slices.Contains(cfg.Warnings, "takt.toml: ignoring colour (not a key Takt reads)") || len(cfg.Warnings) != 2 {
		t.Fatalf("warnings %q", cfg.Warnings)
	}

	// takt config migrate writes a takt.yml that reads the same, and
	// leaves takt.toml.
	path, err := MigrateTOML(dir)
	if err != nil {
		t.Fatal(err)
	}
	yml, err := LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	if yml.Dockerfile != filepath.Join(dir, "ci", "Dockerfile") || yml.Prepare != cfg.Prepare || !reflect.DeepEqual(yml.Secrets, cfg.Secrets) {
		t.Fatalf("migrated %+v from\n%s", yml, TOMLToYAML(cfg))
	}
	if _, err := MigrateTOML(dir); err == nil {
		t.Fatal("migrated over an existing takt.yml")
	}
	if _, err := os.Stat(filepath.Join(dir, "takt.toml")); err != nil {
		t.Fatal("takt.toml went")
	}
}

// With both, takt.yml wins key by key and takt.toml fills in the rest, as
// before.
func TestTakTYMLWinsOverTakTOML(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "takt.toml"), []byte("image = \"ruby:3.3\"\n[prepare]\ncommand = \"bin/setup\"\n[secrets]\nA = {}\nB = {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "takt.yml"), []byte("image: ruby:3.4\nsecrets:\n  B: { from_env: OTHER }\njobs:\n  test: { run: bin/test }\n"), 0o644)
	cfg, _, err := FindAndLoad(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Image != "ruby:3.4" || cfg.Prepare.Command != "bin/setup" || cfg.Secrets["A"].FromEnv != "A" || cfg.Secrets["B"].FromEnv != "OTHER" || len(cfg.Jobs) != 1 {
		t.Fatalf("%+v", cfg)
	}
	if !slices.Contains(cfg.Warnings, TOMLNote) {
		t.Fatalf("warnings %q", cfg.Warnings)
	}
}
