package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// `takt run test` runs takt.yml's test job; everything else keeps the
// meaning it always had: `takt run -- test`, a word takt.yml doesn't name,
// several words, and every project without a takt.yml.
func TestNamedJobResolution(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	yml := "jobs:\n  test: { run: go test ./..., mem: 2G }\n  lint: golangci-lint run\n"
	if err := os.WriteFile(filepath.Join(dir, "takt.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"test"}, "go test ./..."},
		{[]string{"--mem", "4G", "lint"}, "golangci-lint run"},
		{[]string{"--", "test"}, ""},
		{[]string{"--name", "x", "--", "lint"}, ""},
		{[]string{"make"}, ""},
		{[]string{"test", "extra"}, ""},
		{[]string{"echo hi"}, ""},
	} {
		fs := flag.NewFlagSet("submit", flag.ContinueOnError)
		fs.String("mem", "", "")
		fs.String("name", "", "")
		if err := fs.Parse(tc.args); err != nil {
			t.Fatal(err)
		}
		j, err := namedJob(dir, tc.args, fs.Args())
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		got := ""
		if j != nil {
			got = j.Run
		}
		if got != tc.want {
			t.Errorf("%v: named job runs %q, want %q", tc.args, got, tc.want)
		}
	}

	// No takt.yml: a bare word is a command, as it always was.
	plain := t.TempDir()
	if j, err := namedJob(plain, []string{"test"}, []string{"test"}); j != nil || err != nil {
		t.Fatalf("without takt.yml: %+v %v", j, err)
	}

	// A broken takt.yml stops `takt run test` instead of running a command.
	if err := os.WriteFile(filepath.Join(dir, "takt.yml"), []byte("jobs:\n  test: { mem: 2G }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := namedJob(dir, []string{"test"}, []string{"test"}); err == nil || !strings.Contains(err.Error(), "run is required") {
		t.Fatalf("broken takt.yml: %v", err)
	}
}

func TestJoinCommandArgsPreservesBashLC(t *testing.T) {
	// Reproduces dogfood incident: `takt run -- bash -lc "cd /tmp && pwd"`
	// Previously strings.Join stripped quotes, causing `sh -c` to run `bash -lc cd /tmp`
	// (silent cd to $HOME) and then `pwd` in the caller's checkout instead of /tmp.
	cmdStr := joinCommandArgs([]string{"bash", "-lc", "cd /tmp && pwd"})
	out, err := exec.Command("sh", "-c", cmdStr).CombinedOutput()
	if err != nil {
		t.Fatalf("sh -c %q failed: %v (%s)", cmdStr, err, string(out))
	}
	if strings.TrimSpace(string(out)) != "/tmp" {
		t.Fatalf("expected /tmp, got %q (cmd=%s)", strings.TrimSpace(string(out)), cmdStr)
	}

	// Single-arg shell string still works verbatim.
	single := joinCommandArgs([]string{"echo one && echo two"})
	if single != "echo one && echo two" {
		t.Fatalf("expected verbatim single command, got %q", single)
	}
}

func TestResolveEnvFlags(t *testing.T) {
	t.Setenv("TAKT_TEST_DB", "cww_test_branch")
	got := resolveEnvFlags([]string{"EXPLICIT=123", "TAKT_TEST_DB", "DEFINITELY_UNSET_VAR_XYZ"})
	if len(got) != 2 || got[0] != "EXPLICIT=123" || got[1] != "TAKT_TEST_DB=cww_test_branch" {
		t.Fatalf("unexpected resolved env: %+v", got)
	}
}

// --kind, --name's old spelling, still works before the command, with a
// note; after "--" it is the command's own.
func TestDeprecatedKindFlag(t *testing.T) {
	got := deprecatedSubmitArgs([]string{"--kind", "x", "-kind=y", "--", "cmd", "--kind", "z"})
	want := []string{"--name", "x", "--name=y", "--", "cmd", "--kind", "z"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%q", got)
	}
}

// Scripts that still pass --fail-fast (Chat with Work's bin/ci-pick) keep
// working: the flag is dropped, and a command's own --fail-fast stays.
func TestGoneFlagsAreDropped(t *testing.T) {
	got := deprecatedSubmitArgs([]string{"--group", "g", "--fail-fast", "--exclusive", "--", "rspec", "--fail-fast"})
	want := []string{"--group", "g", "--", "rspec", "--fail-fast"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %q, want %q", got, want)
	}
}
