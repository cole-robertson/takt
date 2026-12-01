package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadYAMLJobs(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"ci/Dockerfile": "FROM alpine\n",
		"takt.yml": `
image: ci/Dockerfile
prepare: bin/setup
secrets:
  API_TOKEN:
  MASTER: { from_file: config/master.key }
jobs:
  lint: bin/rubocop
  test:
    run: bin/rails test
    cores: 4
    mem: 6G
    timeout: 25m
    priority: P2
    env: { RAILS_ENV: test, PORT: 3000 }
    secrets: { OPENAI_API_KEY: $(echo sk-test) }
    artifacts: coverage/
  ios:
    run: xcodebuild test
    runs-on: [darwin, xcode]
    gpu-mem: 8000
    timeout: 1500
`,
	})
	cfg, root, err := FindAndLoad(filepath.Join(dir))
	if err != nil {
		t.Fatal(err)
	}
	if root != dir || cfg.Image != "" || cfg.Dockerfile != filepath.Join(dir, "ci/Dockerfile") || cfg.Prepare.Command != "bin/setup" {
		t.Fatalf("root %q image %q dockerfile %q prepare %q", root, cfg.Image, cfg.Dockerfile, cfg.Prepare.Command)
	}
	if got := cfg.JobNames(); !reflect.DeepEqual(got, []string{"ios", "lint", "test"}) {
		t.Fatalf("jobs %v", got)
	}
	test, _ := cfg.Job("test")
	want := Job{Name: "test", Run: "bin/rails test", Cores: 4, MemMB: 6144, TimeoutSec: 1500, Priority: "P2",
		Env: map[string]string{"RAILS_ENV": "test", "PORT": "3000"}, Artifacts: []string{"coverage/"},
		Secrets: map[string]SecretSource{"OPENAI_API_KEY": {Value: "$(echo sk-test)"}}}
	if !reflect.DeepEqual(test, want) {
		t.Fatalf("test job\n got %+v\nwant %+v", test, want)
	}
	if lint, _ := cfg.Job("lint"); lint.Run != "bin/rubocop" {
		t.Fatalf("lint %+v", lint)
	}
	ios, _ := cfg.Job("ios")
	if !reflect.DeepEqual(ios.RunsOn, []string{"darwin", "xcode"}) || ios.GPUMemMB != 8000 || ios.TimeoutSec != 1500 {
		t.Fatalf("ios %+v", ios)
	}
	srcs := cfg.SecretsFor("test")
	if srcs["API_TOKEN"].FromEnv != "API_TOKEN" || srcs["MASTER"].FromFile != "config/master.key" || srcs["OPENAI_API_KEY"].Value == "" {
		t.Fatalf("secrets for test %+v", srcs)
	}
	if _, ok := cfg.SecretsFor("lint")["OPENAI_API_KEY"]; ok {
		t.Fatal("a job's own secrets leaked to another job")
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings %v", cfg.Warnings)
	}
}

func TestLoadYAMLImageForms(t *testing.T) {
	for _, tc := range []struct{ value, image, dockerfile string }{
		{"ruby:3.4", "ruby:3.4", ""},
		{"ghcr.io/example/ci:latest", "ghcr.io/example/ci:latest", ""},
		{".devcontainer", "", ""},
		{"Dockerfile.ci", "", "Dockerfile.ci"},
	} {
		dir := writeFiles(t, map[string]string{
			"takt.yml":                        "image: " + tc.value + "\n",
			"Dockerfile.ci":                   "FROM alpine\n",
			".devcontainer/devcontainer.json": "{}",
		})
		cfg, _, err := FindAndLoad(dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.value, err)
		}
		wantDF := ""
		if tc.dockerfile != "" {
			wantDF = filepath.Join(dir, tc.dockerfile)
		}
		if cfg.Image != tc.image || cfg.Dockerfile != wantDF {
			t.Fatalf("%s: image %q dockerfile %q", tc.value, cfg.Image, cfg.Dockerfile)
		}
	}
}

// Keys Takt doesn't read are named once, never an error: a takt.yml written
// for a newer Takt still runs its jobs on an older one.
func TestLoadYAMLUnknownKeysWarn(t *testing.T) {
	dir := writeFiles(t, map[string]string{"takt.yml": `
macos: ghcr.io/cirruslabs/macos-sequoia-xcode:latest
jobs:
  test:
    run: go test ./...
    needs: [lint]
`})
	cfg, _, err := FindAndLoad(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 1 || cfg.Warnings[0] != "takt.yml: ignoring macos, jobs.test.needs (not a key Takt reads)" {
		t.Fatalf("warnings %q", cfg.Warnings)
	}
	if j, ok := cfg.Job("test"); !ok || j.Run != "go test ./..." {
		t.Fatalf("job %+v", j)
	}
}

func TestLoadYAMLErrorsNameFileLineAndKey(t *testing.T) {
	for body, want := range map[string]string{
		"jobs:\n  test:\n    mem: 6G\n":                          "takt.yml:3: jobs.test: run is required",
		"jobs:\n  test:\n    run: x\n    mem: 6Q\n":              `takt.yml:4: jobs.test.mem: "6Q" is not a size (use 512M or 6G)`,
		"jobs:\n  test:\n    run: x\n    cores: many\n":          `takt.yml:4: jobs.test.cores: "many" is not a whole number`,
		"jobs:\n  test:\n    run: x\n    timeout: soon\n":        `takt.yml:4: jobs.test.timeout: "soon" is not a timeout`,
		"jobs:\n  test:\n    run: x\n    runs-on: on:gpubox\n":   "takt.yml:4: jobs.test.runs-on: on:gpubox names a machine",
		"jobs:\n  test:\n    run: x\n    priority: urgent\n":     `takt.yml:4: jobs.test.priority: unknown priority "urgent"`,
		"jobs:\n  'run tests':\n    run: x\n":                    `takt.yml:2: jobs: "run tests" is not a job name`,
		"jobs: [test]\n":                                         "takt.yml:1: jobs: expected job names",
		"image: ci/Dockerfile\n":                                 "takt.yml:1: image: ci/Dockerfile does not exist",
		"secrets:\n  A: { from_env: X, from_file: y }\n":         "takt.yml:2: secrets.A: set from_env or from_file, not both",
		"secrets:\n  A: ''\n":                                    "takt.yml:2: secrets.A: is empty",
		"jobs:\n  test:\n    run: x\n   mem: 1G\n":               "takt.yml: line ",
		"- just\n- a list\n":                                     "takt.yml:1: expected keys (image, prepare, secrets, windows, jobs) at the top",
		"jobs:\n  test:\n    run: x\n    env: [A=1]\n":           "takt.yml:4: jobs.test.env: expected NAME: value pairs",
		"jobs:\n  test:\n    run: x\n    here: sometimes\n":      "takt.yml:4: jobs.test.here: expected true or false",
		"secrets:\n  A: { from_vault: x }\n":                     `takt.yml:2: secrets.A: unknown key "from_vault"`,
		"jobs:\n  test:\n    run: x\n    runs-on: { os: mac }\n": "takt.yml:4: jobs.test.runs-on: expected a value or a list",
	} {
		dir := writeFiles(t, map[string]string{"takt.yml": body})
		_, _, err := FindAndLoad(dir)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q:\n got %v\nwant %q", body, err, want)
		}
	}
}

func TestEmptyTaktYMLIsNoConfig(t *testing.T) {
	for _, body := range []string{"", "# nothing yet\n", stub} {
		dir := writeFiles(t, map[string]string{"takt.yml": body})
		cfg, _, err := FindAndLoad(dir)
		if err != nil || cfg == nil || len(cfg.Jobs) != 0 || len(cfg.Warnings) != 0 {
			t.Fatalf("%q: cfg %+v err %v", body, cfg, err)
		}
	}
}

// Projects with only a takt.toml (Chat with Work, RubyLLM, fastframe,
// ZapFast) read exactly as before; one that adds a takt.yml beside it gets
// takt.yml's keys first and takt.toml's for the rest.
func TestTaktTOMLAloneAndBesideTaktYML(t *testing.T) {
	toml := "dockerfile = \"ci.Dockerfile\"\n[prepare]\ncommand = \"bin/setup\"\n[secrets]\nMASTER = { from_file = \"config/master.key\" }\nTOKEN = { from_env = \"OLD_TOKEN\" }\n"
	dir := writeFiles(t, map[string]string{"takt.toml": toml, "ci.Dockerfile": "FROM alpine\n"})
	cfg, _, err := FindAndLoad(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dockerfile != "ci.Dockerfile" || cfg.Prepare.Command != "bin/setup" || len(cfg.Secrets) != 2 || len(cfg.Jobs) != 0 {
		t.Fatalf("takt.toml alone: %+v", cfg)
	}

	dir = writeFiles(t, map[string]string{"takt.toml": toml, "ci.Dockerfile": "FROM alpine\n", "takt.yml": `
secrets:
  TOKEN: $NEW_TOKEN
jobs:
  test: bin/rails test
`})
	cfg, _, err = FindAndLoad(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dockerfile != "ci.Dockerfile" || cfg.Prepare.Command != "bin/setup" {
		t.Fatalf("takt.toml's image and prepare should fill in: %+v", cfg)
	}
	if cfg.Secrets["TOKEN"].Value != "$NEW_TOKEN" || cfg.Secrets["MASTER"].FromFile != "config/master.key" {
		t.Fatalf("secrets %+v", cfg.Secrets)
	}
	if !reflect.DeepEqual(cfg.Files, []string{"takt.yml", "takt.toml"}) {
		t.Fatalf("files %v", cfg.Files)
	}

	// takt.yml's image replaces takt.toml's dockerfile as one choice.
	dir = writeFiles(t, map[string]string{"takt.toml": toml, "ci.Dockerfile": "FROM alpine\n", "takt.yml": "image: ruby:3.4\n"})
	cfg, _, _ = FindAndLoad(dir)
	if cfg.Image != "ruby:3.4" || cfg.Dockerfile != "" {
		t.Fatalf("image %q dockerfile %q", cfg.Image, cfg.Dockerfile)
	}
}

func TestResolveSecretsExpandsLikeDotenv(t *testing.T) {
	dir := writeFiles(t, map[string]string{"key.txt": "from-a-file\n"})
	t.Setenv("TAKT_TEST_TOKEN", "tok-1")
	got, err := ResolveSecrets(dir, map[string]SecretSource{
		"PLAIN":   {Value: "literal"},
		"VAR":     {Value: "$TAKT_TEST_TOKEN"},
		"BRACED":  {Value: "pre-${TAKT_TEST_TOKEN}-post"},
		"COMMAND": {Value: `$(cat key.txt | tr a-z A-Z)`},
		"QUOTED":  {Value: `$(printf '%s' "a b")`},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"PLAIN": "literal", "VAR": "tok-1", "BRACED": "pre-tok-1-post", "COMMAND": "FROM-A-FILE", "QUOTED": "a b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	_, err = ResolveSecrets(dir, map[string]SecretSource{"GONE": {Value: "$TAKT_TEST_UNSET_VAR"}})
	if err == nil || !strings.Contains(err.Error(), `secret "GONE" is empty`) {
		t.Fatalf("unset var: %v", err)
	}
	_, err = ResolveSecrets(dir, map[string]SecretSource{"FAILS": {Value: "$(echo nope >&2; exit 3)"}})
	if err == nil || !strings.Contains(err.Error(), `secret "FAILS": expanding its value failed`) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("failing command: %v", err)
	}
}

func TestApplyNamedJobFlagsWin(t *testing.T) {
	nj := Job{Name: "test", Run: "bin/rails test", RunsOn: []string{"gpu"}, Cores: 4, MemMB: 6144, TimeoutSec: 1500,
		Env: map[string]string{"B": "2", "A": "1"}, Artifacts: []string{"coverage/"}}

	var plain model.Job
	nj.Apply(&plain)
	if plain.Command != "bin/rails test" || plain.Kind != "test" || plain.NamedJob != "test" || plain.Needs.Cores != 4 ||
		plain.Needs.MemMB != 6144 || plain.TimeoutSec != 1500 || !reflect.DeepEqual(plain.Env, []string{"A=1", "B=2"}) ||
		!reflect.DeepEqual(plain.Needs.Features, []string{"gpu"}) {
		t.Fatalf("applied %+v", plain)
	}

	flags := model.Job{Kind: "my name", Env: []string{"A=9"}, TimeoutSec: 60, Needs: model.Needs{Cores: 8, Features: []string{"arm64", "gpu"}}}
	nj.Apply(&flags)
	if flags.Kind != "my name" || flags.Needs.Cores != 8 || flags.Needs.MemMB != 6144 || flags.TimeoutSec != 60 ||
		!reflect.DeepEqual(flags.Env, []string{"A=1", "B=2", "A=9"}) || !reflect.DeepEqual(flags.Needs.Features, []string{"gpu", "arm64"}) {
		t.Fatalf("flags should win: %+v", flags)
	}
}

// windows: says what a project's Windows jobs need: a PowerShell setup
// script, kept as written (one step a line), and variables for its jobs.
// takt.toml has no such key: a [windows] table there is an unknown key.
func TestLoadYAMLWindows(t *testing.T) {
	dir := writeFiles(t, map[string]string{"takt.yml": `
windows:
  setup: |
    winget install --id RubyInstallerTeam.RubyWithDevKit.3.4 -e --silent
    gem install bundler
  env:
    VCPKG_INSTALLATION_ROOT: C:\vcpkg
  cache: C:\x
`})
	cfg, _, err := FindAndLoad(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := WindowsConfig{
		Setup: "winget install --id RubyInstallerTeam.RubyWithDevKit.3.4 -e --silent\ngem install bundler",
		Env:   map[string]string{"VCPKG_INSTALLATION_ROOT": `C:\vcpkg`},
	}
	if !reflect.DeepEqual(cfg.Windows, want) || !cfg.Windows.Declared() {
		t.Fatalf("windows\n got %+v\nwant %+v", cfg.Windows, want)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "windows.cache") {
		t.Fatalf("warnings %v", cfg.Warnings)
	}

	for body, wantErr := range map[string]string{
		"windows: winget install x\n":         "takt.yml:1: windows: expected setup and env",
		"windows:\n  setup: [a, b]\n":         "takt.yml:2: windows.setup: expected a PowerShell script",
		"windows:\n  env:\n    PATH: C:\\x\n": "windows.env: PATH can't be set here",
		"windows:\n  env:\n    'MY VAR': x\n": `windows.env: "MY VAR" is not a variable name`,
		"windows:\n  env: [A]\n":              "windows.env: expected NAME: value pairs",
	} {
		dir := writeFiles(t, map[string]string{"takt.yml": body})
		if _, _, err := FindAndLoad(dir); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%q:\n got %v\nwant %q", body, err, wantErr)
		}
	}

	dir = writeFiles(t, map[string]string{"takt.toml": "[windows]\nsetup = \"winget install x\"\n"})
	cfg, _, err = FindAndLoad(dir)
	if err != nil || cfg.Windows.Declared() || len(cfg.Unknown) == 0 {
		t.Fatalf("takt.toml windows: %+v %v", cfg, err)
	}
}
