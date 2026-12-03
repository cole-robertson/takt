//go:build !windows

package worker

import (
	"bytes"
	"context"
	"fmt"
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

func TestContainerStartsComposeSidecars(t *testing.T) {
	dir := dockerTest(t)
	_ = os.MkdirAll(filepath.Join(dir, ".devcontainer"), 0o755)
	compose := "services:\n  app:\n    image: alpine:3.20\n    environment:\n      SIDE_HOST: side\n    depends_on: [side]\n    shm_size: 256mb\n  side:\n    image: alpine:3.20\n    command: sleep 300\n"
	if err := os.WriteFile(filepath.Join(dir, ".devcontainer", "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	id := "compose-" + time.Now().Format("150405.000")
	var out bytes.Buffer
	res := runInContainer(context.Background(), ExecRequest{JobID: id, WorkDir: dir, RepoID: "takt-test",
		Command:   `getent hosts "$SIDE_HOST" >/dev/null && df -m /dev/shm | tail -1 | awk '{print "shm=" $2}'`,
		Container: &model.Container{Compose: []string{".devcontainer/compose.yaml"}, Service: "app"}}, dir, &out)
	if res.ExitCode != 0 || !strings.Contains(out.String(), "shm=256") {
		t.Fatalf("exit %d %q %q: %s", res.ExitCode, res.FailReason, res.InfraError, out.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if left, _ := docker(ctx, "compose", "ls", "-a", "-q"); strings.Contains(left, containerName(id, 0)) {
		t.Fatal("sidecar project left behind")
	}
}

func TestCargoTargetIsPerProject(t *testing.T) {
	dir := dockerTest(t)
	_ = os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte("[package]\nname=\"x\"\n"), 0o644)
	env := map[string]string{}
	mounts, release := cacheMounts(context.Background(), dir, "takt-test-cargo", "alpine:3.20", "", env)
	defer release()
	if env["CARGO_TARGET_DIR"] != "/takt-target" {
		t.Fatalf("env %v", env)
	}
	found := false
	for _, m := range mounts {
		if strings.Contains(m, "/cargo-target,dst=/takt-target") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no per-project target mount in %v", mounts)
	}
}

func TestContainerSaysWhenAChildIsKilledAtTheCap(t *testing.T) {
	dir := dockerTest(t)
	fastOOMPoll(t)
	run := func(exit int) (ExecResult, string) {
		var out bytes.Buffer
		// The child is killed at the cap; the job goes on without it.
		res := runInContainer(context.Background(), ExecRequest{JobID: fmt.Sprintf("childoom-%d-%s", exit, time.Now().Format("150405.000")),
			Command: fmt.Sprintf(`echo -1000 > /proc/self/oom_score_adj; (echo 1000 > /proc/self/oom_score_adj; x=$(head -c 300000000 /dev/zero | tr '\0' a); echo ${#x}) ; sleep 2; exit %d`, exit), WorkDir: dir, MemMB: 64, RepoID: "takt-test",
			Container: &model.Container{Image: "alpine:3.20"}}, dir, &out)
		return res, out.String()
	}
	res, out := run(1)
	if res.ExitCode != 137 || !strings.HasPrefix(res.FailReason, "killed: memory cap ") || res.OOMKills < 1 || !strings.Contains(out, "killed at its memory cap (64M)") {
		t.Fatalf("failed job: %+v: %s", res, out)
	}
	res, out = run(0)
	if res.ExitCode != 0 || res.FailReason != "" || res.OOMKills < 1 {
		t.Fatalf("passed job: %+v: %s", res, out)
	}
}

func TestPageCacheIsNotUsage(t *testing.T) {
	dockerTest(t)
	// On disk, not /tmp: files on a tmpfs really are memory.
	home, _ := os.UserHomeDir()
	_ = os.MkdirAll(filepath.Join(home, ".cache"), 0o755)
	dir, err := os.MkdirTemp(filepath.Join(home, ".cache"), "takt-pagecache-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	var out bytes.Buffer
	// Write and read 400 MB of files under a 256 MB cap: cache, not need.
	res := runInContainer(context.Background(), ExecRequest{JobID: "cache-" + time.Now().Format("150405.000"),
		Command: `for i in 1 2 3 4; do head -c 100000000 /dev/urandom > f$i; done; cat f* > /dev/null; sleep 2; rm f*`,
		WorkDir: dir, MemMB: 256, RepoID: "takt-test", Container: &model.Container{Image: "alpine:3.20"}}, dir, &out)
	if res.ExitCode != 0 {
		t.Fatalf("exit %d %q: %s", res.ExitCode, res.FailReason, out.String())
	}
	if res.PeakMemMB > 128 {
		t.Fatalf("page cache counted as usage: %dMB", res.PeakMemMB)
	}
}

func TestImageVolumeMountsKeepDeclaredVolumesPerProject(t *testing.T) {
	taken := []string{"type=volume,src=takt-p-cache,dst=/takt-cache", "type=bind,src=/x,dst=/root/.cargo/registry"}
	got := imageVolumeMounts("p", []string{"/xwin-cache", "/work/repo", "/work", "/work/repo/tmp", "/takt-cache", "/root/.cargo/registry/", "relative", "/"}, taken, "/work/repo", "/work/repo/sub")
	want := []string{"type=volume,src=takt-p-vol-xwin-cache,dst=/xwin-cache"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSidecarLimitOverrideLimitsOnlyUnlimitedServices(t *testing.T) {
	if got := sidecarOverride(nil, nil, 1024, ""); got != "" {
		t.Fatalf("nothing to limit, got %q", got)
	}
	got := sidecarOverride(nil, []string{"postgres"}, 1536, "")
	if got != `{"services":{"postgres":{"mem_limit":"1536m","memswap_limit":"1536m"}}}` {
		t.Fatalf("got %q", got)
	}
}

// With takt-containers.slice every sidecar starts in it, beside the job;
// the ones without a memory limit of their own also get the allowance.
func TestSidecarOverridePutsSidecarsInTheContainersSlice(t *testing.T) {
	if got := sidecarOverride([]string{"db"}, nil, 1024, ""); got != "" {
		t.Fatalf("nothing to change, got %q", got)
	}
	got := sidecarOverride([]string{"db", "cache"}, []string{"cache"}, 512, ContainersSlice)
	if got != `{"services":{"cache":{"cgroup_parent":"takt-containers.slice","mem_limit":"512m","memswap_limit":"512m"},"db":{"cgroup_parent":"takt-containers.slice"}}}` {
		t.Fatalf("got %q", got)
	}
}

// The probe reads Docker's cgroup driver and whether it runs rootless.
func TestParseDockerInfoReadsTheCgroupDriver(t *testing.T) {
	e := parseDockerInfo(`linux/x86_64 24 67108864000 systemd ["name=seccomp,profile=builtin","name=cgroupns"] {"nvidia":{"path":"nvidia-container-runtime"},"runc":{"path":"runc"}}`)
	if e == nil || e.Platform != "linux/amd64" || e.CPUs != 24 || e.MemMB != 64000 || e.CgroupDriver != "systemd" || e.Rootless || !e.GPU {
		t.Fatalf("%+v", e)
	}
	e = parseDockerInfo(`linux/aarch64 8 8589934592 cgroupfs ["name=rootless","name=cgroupns"] {"runc":{"path":"runc"}}`)
	if e == nil || e.CgroupDriver != "cgroupfs" || !e.Rootless || e.GPU {
		t.Fatalf("%+v", e)
	}
	if driver, rootless := parseCgroupInfo(`systemd ["name=rootless"]`); driver != "systemd" || !rootless {
		t.Fatalf("%q %v", driver, rootless)
	}
}

func TestASidecarKilledAtItsCapIsNamedInTheLog(t *testing.T) {
	dir := dockerTest(t)
	_ = os.MkdirAll(filepath.Join(dir, ".devcontainer"), 0o755)
	// side fills 200 MB under a 64 MB limit, so the kernel kills it.
	compose := "services:\n  app:\n    image: alpine:3.20\n    depends_on: [side]\n  side:\n    image: alpine:3.20\n    mem_limit: 64m\n    command: sh -c 'sleep 1; x=$$(head -c 200000000 /dev/zero | tr \"\\\\0\" a); sleep 300'\n"
	if err := os.WriteFile(filepath.Join(dir, ".devcontainer", "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res := runInContainer(context.Background(), ExecRequest{JobID: "oomside-" + time.Now().Format("150405.000"), WorkDir: dir, RepoID: "takt-test",
		Command:   `sleep 6; exit 1`,
		Container: &model.Container{Compose: []string{".devcontainer/compose.yaml"}, Service: "app"}}, dir, &out)
	if !strings.Contains(out.String(), "side was killed at its") || !strings.Contains(res.FailReason, "side was killed") {
		t.Fatalf("exit %d %q:\n%s", res.ExitCode, res.FailReason, out.String())
	}
}
