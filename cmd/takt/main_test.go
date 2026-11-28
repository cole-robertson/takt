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
