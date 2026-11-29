//go:build !windows

package worker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestJobFromProject(t *testing.T) {
	if id, ok := jobFromProject("takt-20261129-081326-e09c92fe-r1"); !ok || id != "20261129-081326-e09c92fe" {
		t.Fatalf("got %q %v", id, ok)
	}
	if _, ok := jobFromProject("myapp"); ok {
		t.Fatal("foreign project matched")
	}
}

func TestParseDockerSize(t *testing.T) {
	for in, want := range map[string]int{"1.5GiB": 1536, "512MiB": 512, "800kB": 0, "2GB": 1907} {
		if got := parseDockerSize(in); got != want {
			t.Errorf("%s: got %d want %d", in, got, want)
		}
	}
	if got := stripANSI("\x1b[2J\x1b[H12MiB / 1GiB|3.5%"); got != "12MiB / 1GiB|3.5%" {
		t.Errorf("stripANSI: %q", got)
	}
}

// TAKT_DOCKER_TEST=1 runs these against the machine's real Docker daemon.
func dockerTest(t *testing.T) string {
	if os.Getenv("TAKT_DOCKER_TEST") == "" {
		t.Skip("set TAKT_DOCKER_TEST=1 to run against Docker")
	}
	dir := t.TempDir()
	return dir
}

func TestContainerRunsWithEnvCapAndUsage(t *testing.T) {
	dir := dockerTest(t)
	var out bytes.Buffer
	req := ExecRequest{
		JobID: "test-" + time.Now().Format("150405.000"), Command: `echo "secret=$SECRET_X cores=$TAKT_CORES"; touch made-by-root; x=$(head -c 60000000 /dev/zero | tr '\0' a); sleep 2; echo ${#x}; exit 3`,
		WorkDir: dir, Cores: 2, MemMB: 256, Env: []string{"SECRET_X=hunter22"}, RepoID: "takt-test",
		Container: &model.Container{Image: "alpine:3.20"},
	}
	res := runInContainer(context.Background(), req, dir, &out)
	if res.ExitCode != 3 {
		t.Fatalf("exit %d infra=%q fail=%q out=%s", res.ExitCode, res.InfraError, res.FailReason, out.String())
	}
	if !strings.Contains(out.String(), "secret=hunter22 cores=2") {
		t.Fatalf("env not passed: %s", out.String())
	}
	info, err := os.Stat(filepath.Join(dir, "made-by-root"))
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); int(st.Uid) != os.Getuid() {
		t.Fatalf("file left owned by uid %d", st.Uid)
	}
	if res.PeakMemMB < 50 {
		t.Errorf("peak %dMB not measured", res.PeakMemMB)
	}
	t.Logf("peak=%dMB avg=%.1f peak=%.1f cores", res.PeakMemMB, res.AvgCPUCores, res.PeakCPUCores)
}

func TestContainerMemoryCapIsOOM(t *testing.T) {
	dir := dockerTest(t)
	var out bytes.Buffer
	req := ExecRequest{
		JobID: "oom-" + time.Now().Format("150405.000"), Command: `sleep 2; dd if=/dev/zero bs=1M count=400 | od >/dev/null & x=$(head -c 300000000 /dev/zero | tr '\0' a); echo ${#x}`,
		WorkDir: dir, MemMB: 64, RepoID: "takt-test", Container: &model.Container{Image: "alpine:3.20"},
	}
	res := runInContainer(context.Background(), req, dir, &out)
	if res.ExitCode != 137 || !strings.HasPrefix(res.FailReason, "killed: memory cap ") {
		t.Fatalf("want memory cap kill, got exit %d %q %q: %s", res.ExitCode, res.FailReason, res.InfraError, out.String())
	}
	if res.PeakMemMB < 40 {
		t.Errorf("peak %dMB not measured", res.PeakMemMB)
	}
}

func TestContainerCancelKillsIt(t *testing.T) {
	dir := dockerTest(t)
	id := "cancel-" + time.Now().Format("150405.000")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(3 * time.Second); cancel() }()
	t0 := time.Now()
	res := runInContainer(ctx, ExecRequest{JobID: id, Command: "sleep 300", WorkDir: dir, RepoID: "takt-test",
		Container: &model.Container{Image: "alpine:3.20"}}, dir, &bytes.Buffer{})
	if time.Since(t0) > 30*time.Second || res.ExitCode == 0 {
		t.Fatalf("not killed: %+v after %s", res, time.Since(t0))
	}
	if left := ListJobContainers()[sanitizeUnit(id)]; left {
		t.Fatal("container left behind")
	}
}
