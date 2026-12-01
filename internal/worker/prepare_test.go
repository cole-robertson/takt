//go:build !windows

package worker

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A failing prepare stops the job where it fails: a line in the middle of a
// multi-line prepare too (the job 20261201-005828 kept going), and the
// job's command never runs.
func TestPosixPreparedStopsAtTheFirstFailure(t *testing.T) {
	run := func(script string) (string, int) {
		out, err := exec.Command("sh", "-c", script).CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return string(out), code
	}
	out, code := run(posixPrepared("echo one\nsh -c 'exit 5'\necho two", "echo COMMAND"))
	if code != 5 || strings.Contains(out, "two") || strings.Contains(out, "COMMAND") || !strings.Contains(out, "takt: prepare failed (exit 5)") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	// The command runs without set -e, as it would on its own.
	out, code = run(posixPrepared("echo prepared", "false; echo after; exit 3"))
	if code != 3 || !strings.Contains(out, "after") || strings.Contains(out, "prepare failed") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if posixPrepared("", "make") != "make" {
		t.Fatal("no prepare, no wrapper")
	}
}

func TestPrepareWatchNamesThePrepareFailure(t *testing.T) {
	var buf bytes.Buffer
	w := &prepareWatch{w: &buf}
	_, _ = w.Write([]byte("installing\r\ntakt: prepare fa"))
	_, _ = w.Write([]byte("iled (exit 7)\r\n"))
	if got := w.verdict(ExecResult{ExitCode: 7}); got.FailReason != "prepare failed (exit 7)" {
		t.Fatalf("%+v", got)
	}
	if buf.String() != "installing\r\ntakt: prepare failed (exit 7)\r\n" {
		t.Fatalf("output changed: %q", buf.String())
	}
	// Another code (the command's own), an infra failure, or no such line:
	// the reason stays the runner's.
	if got := w.verdict(ExecResult{ExitCode: 1}); got.FailReason != "" {
		t.Fatalf("%+v", got)
	}
	if got := w.verdict(ExecResult{ExitCode: 7, InfraError: "timeout"}); got.FailReason != "" {
		t.Fatalf("%+v", got)
	}
	w = &prepareWatch{w: &buf}
	_, _ = w.Write([]byte("echo takt: prepare failed (exit 7) later\n"))
	if got := w.verdict(ExecResult{ExitCode: 7}); got.FailReason != "" {
		t.Fatalf("%+v", got)
	}
}

// The macOS VM's script: prepare's failure ends it with that reason.
func TestMacVMScriptStopsOnPrepare(t *testing.T) {
	dir := t.TempDir()
	script := macVMScript([]string{"X=1"}, dir, "echo prep $X\nfalse\necho not-here", "echo COMMAND")
	var out bytes.Buffer
	cmd := exec.Command("bash", "-s")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(script), &out, &out
	err := cmd.Run()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 1 || strings.Contains(out.String(), "\nnot-here") || strings.Contains(out.String(), "\nCOMMAND") || !strings.Contains(out.String(), "prep 1") {
		t.Fatalf("%v:\n%s", err, out.String())
	}
	w := &prepareWatch{w: &bytes.Buffer{}}
	_, _ = w.Write(out.Bytes())
	if got := w.verdict(ExecResult{ExitCode: 1}); got.FailReason != "prepare failed (exit 1)" {
		t.Fatalf("%+v\n%s", got, out.String())
	}
}

// In place (--here, or with the coordinator down) a prepare runs first too,
// and RunExec reports its failure as the job's.
func TestRunExecHereStopsOnPrepare(t *testing.T) {
	if !hasSystemdUser() {
		t.Skip("jobs run in place only under systemd")
	}
	var out bytes.Buffer
	res := RunExec(context.Background(), ExecRequest{
		JobID: "prepare-test-" + time.Now().Format("150405.000"), Command: "echo COMMAND", PrepareCmd: "echo preparing\nexit 4",
		WorkDir: t.TempDir(), Cores: 1, MemMB: 256, Priority: model.PriorityCheck,
	}, &out)
	if res.ExitCode != 4 || res.FailReason != "prepare failed (exit 4)" || strings.Contains(out.String(), "COMMAND") {
		t.Fatalf("%+v\n%s", res, out.String())
	}
}

// In the project's container (TAKT_DOCKER_TEST=1).
func TestContainerStopsOnPrepare(t *testing.T) {
	dir := dockerTest(t)
	var out bytes.Buffer
	req := ExecRequest{
		JobID: "prepare-" + time.Now().Format("150405.000"), Command: "echo COMMAND", PrepareCmd: "echo preparing\nfalse\necho not-here",
		WorkDir: dir, Cores: 1, MemMB: 256, RepoID: "takt-test", Container: &model.Container{Image: "alpine:3.20"},
	}
	watch := &prepareWatch{w: &out}
	res := watch.verdict(runInContainer(context.Background(), req, dir, watch))
	if res.ExitCode != 1 || res.FailReason != "prepare failed (exit 1)" || strings.Contains(out.String(), "\nCOMMAND") || strings.Contains(out.String(), "\nnot-here") {
		t.Fatalf("%+v\n%s", res, out.String())
	}
}
