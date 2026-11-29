//go:build !windows

package worker

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestIsRootUser(t *testing.T) {
	for u, want := range map[string]bool{"root": true, "0": true, "0:0": true, "root:wheel": true, "": false, "dev": false, "1000:1000": false} {
		if got := isRootUser(u); got != want {
			t.Errorf("%q: got %v", u, got)
		}
	}
}

func buildTestImage(t *testing.T, tag, dockerfile string) {
	t.Helper()
	cmd := exec.Command(dockerBin(), "build", "-q", "-t", tag, "-")
	cmd.Stdin = strings.NewReader(dockerfile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", tag, err, out)
	}
}

func runTestJob(t *testing.T, dir string, c *model.Container, command string) (ExecResult, string) {
	t.Helper()
	var out bytes.Buffer
	req := ExecRequest{JobID: "test-" + time.Now().Format("150405.000"), Command: command, WorkDir: dir,
		Cores: 1, MemMB: 512, RepoID: "takt-test-user", Container: c}
	res := runInContainer(context.Background(), req, dir, &out)
	return res, out.String()
}

func TestRootImageRunsAsTheWorkersUser(t *testing.T) {
	dir := dockerTest(t)
	uid, _ := hostIDs()
	res, out := runTestJob(t, dir, &model.Container{Image: "alpine:3.20"},
		`id -u; echo "who=$(whoami)"; touch "$HOME/x" && echo home-ok; printf '#!/bin/sh\necho exec-ok\n' > "$HOME/run.sh" && chmod +x "$HOME/run.sh" && "$HOME/run.sh"; echo "xdg=$XDG_CACHE_HOME"; mkdir ro && chmod 555 ro && (touch ro/f 2>/dev/null && echo ro-written || echo ro-refused); touch /takt-cache/x && echo cache-ok`)
	if res.ExitCode != 0 {
		t.Fatalf("exit %d: %s", res.ExitCode, out)
	}
	for _, want := range []string{fmt.Sprintf("\n%d\n", uid), "who=takt", "home-ok", "exec-ok", "xdg=/takt-cache/xdg", "ro-refused", "cache-ok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestImageUserIsGivenTheWorkersUID(t *testing.T) {
	dir := dockerTest(t)
	uid, _ := hostIDs()
	buildTestImage(t, "takt-test-user:named", "FROM alpine:3.20\nRUN adduser -D -u 4321 dev\nUSER dev\n")
	res, out := runTestJob(t, dir, &model.Container{Image: "takt-test-user:named"},
		`echo "who=$(id -un) uid=$(id -u) home=$HOME"; touch "$HOME/x" && touch made && echo writes-ok`)
	if res.ExitCode != 0 {
		t.Fatalf("exit %d: %s", res.ExitCode, out)
	}
	if want := fmt.Sprintf("who=dev uid=%d home=/home/dev", uid); !strings.Contains(out, want) || !strings.Contains(out, "writes-ok") {
		t.Fatalf("want %q and writes-ok in:\n%s", want, out)
	}
}

func TestDevcontainerRootIsHonoured(t *testing.T) {
	dir := dockerTest(t)
	res, out := runTestJob(t, dir, &model.Container{Image: "alpine:3.20", User: "root"}, `id -u`)
	if res.ExitCode != 0 || !strings.Contains(out, "\n0\n") {
		t.Fatalf("exit %d: %s", res.ExitCode, out)
	}
}

func TestBubblewrapSandboxWorksInAJob(t *testing.T) {
	dir := dockerTest(t)
	buildTestImage(t, "takt-test-user:bwrap", "FROM alpine:3.20\nRUN apk add --no-cache bubblewrap\n")
	res, out := runTestJob(t, dir, &model.Container{Image: "takt-test-user:bwrap"},
		`bwrap --unshare-all --ro-bind / / --proc /proc --dev /dev --tmpfs /tmp sh -c 'echo inside-$(id -u)' && echo bwrap-ok`)
	if res.ExitCode != 0 || !strings.Contains(out, "bwrap-ok") {
		t.Fatalf("exit %d: %s", res.ExitCode, out)
	}
}

func TestPrepareRunsInTheContainerBeforeTheJob(t *testing.T) {
	dir := dockerTest(t)
	var out bytes.Buffer
	req := ExecRequest{JobID: "prep-" + time.Now().Format("150405.000"), WorkDir: dir, RepoID: "takt-test-user",
		Cores: 1, MemMB: 256, Container: &model.Container{Image: "alpine:3.20"},
		PrepareCmd: "echo prepared > prepared.txt", Command: "cat prepared.txt; test -f /.dockerenv && echo in-container"}
	res := runInContainer(context.Background(), req, dir, &out)
	if res.ExitCode != 0 || !strings.Contains(out.String(), "prepared\nin-container") {
		t.Fatalf("exit %d:\n%s", res.ExitCode, out.String())
	}
	out.Reset()
	req.JobID += "b"
	req.PrepareCmd = "exit 7"
	res = runInContainer(context.Background(), req, dir, &out)
	if res.ExitCode != 7 || !strings.Contains(out.String(), "prepare failed (exit 7)") || strings.Contains(out.String(), "in-container") {
		t.Fatalf("a failing prepare didn't stop the job: exit %d:\n%s", res.ExitCode, out.String())
	}
}
