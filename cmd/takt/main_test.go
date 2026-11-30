package main

import (
	"os/exec"
	"strings"
	"testing"
)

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
