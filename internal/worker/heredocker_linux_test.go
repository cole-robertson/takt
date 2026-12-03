package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDockerd is a Docker daemon on a unix socket that records the bodies
// of the requests it gets and answers attach by echoing what it reads.
type fakeDockerd struct {
	sock   string
	mu     sync.Mutex
	bodies map[string][]map[string]any
}

func startFakeDockerd(t *testing.T) *fakeDockerd {
	t.Helper()
	f := &fakeDockerd{sock: filepath.Join(t.TempDir(), "docker.sock"), bodies: map[string][]map[string]any{}}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/attach") {
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = rw.Flush()
			in, _ := io.ReadAll(rw) // until the client closes its side
			_, _ = conn.Write(append(in, []byte(" bye")...))
			return
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		f.mu.Lock()
		f.bodies[apiPath(r.URL.Path)] = append(f.bodies[apiPath(r.URL.Path)], m)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Id":"abc"}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return f
}

func (f *fakeDockerd) got(path string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[path]
}

// startTestHereDocker starts a job's endpoint in front of a fake daemon,
// with takt-containers.slice set up.
// stoppedSlices are the slices the test's endpoint stopped as it closed.
var stoppedSlices []string

func startTestHereDocker(t *testing.T, req ExecRequest) (*hereDocker, *fakeDockerd, *[]string) {
	t.Helper()
	f := startFakeDockerd(t)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("HOME", t.TempDir())
	oldSock, oldParent, oldRemove := hereDockerSock, hereDockerCgroupParent, removeLabelled
	hereDockerSock = f.sock
	hereDockerCgroupParent = func() string { return ContainersSlice }
	var removed []string
	removeLabelled = func(job string, attempt int) int {
		removed = append(removed, AttemptKey(job, attempt))
		return 2
	}
	t.Cleanup(func() { hereDockerSock, hereDockerCgroupParent, removeLabelled = oldSock, oldParent, oldRemove })
	oldStop := stopSlice
	stoppedSlices = nil
	stopSlice = func(s string) { stoppedSlices = append(stoppedSlices, s) }
	t.Cleanup(func() { stopSlice = oldStop })
	d := startHereDocker(req, "", nil)
	if d == nil {
		t.Fatal("no endpoint")
	}
	return d, f, &removed
}

func unixClient(sock string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
}

func TestHereDockerContainsTheJobsContainers(t *testing.T) {
	d, f, removed := startTestHereDocker(t, ExecRequest{JobID: "20261203-110335-c353bbf2", Attempt: 1, MemMB: 2048})
	if !strings.HasPrefix(d.env(), "DOCKER_HOST=unix://") {
		t.Fatalf("env %q", d.env())
	}
	c := unixClient(d.sock)
	// What `docker run --memory 8g --cgroup-parent elsewhere` sends.
	body := `{"Image":"alpine","Labels":{"app":"bench"},"HostConfig":{"Memory":8589934592,"MemorySwap":-1,"CgroupParent":"elsewhere.slice","ShmSize":67108864}}`
	resp, err := c.Post("http://docker/v1.47/containers/create?name=agent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	// A body of unknown length goes chunked, as compose's may.
	pr, pw := io.Pipe()
	go func() { _, _ = pw.Write([]byte(`{"Image":"postgres"}`)); _ = pw.Close() }()
	resp, err = c.Post("http://docker/containers/create", "application/json", pr)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	resp, err = c.Post("http://docker/v1.47/networks/create", "application/json", strings.NewReader(`{"Name":"bench_default"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	resp, err = c.Get("http://docker/v1.47/containers/json")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	created := f.got("/containers/create")
	if len(created) != 2 {
		t.Fatalf("created %v", created)
	}
	slice := "takt-containers-20261203_110335_c353bbf2_r1.slice"
	for i, m := range created {
		hc := m["HostConfig"].(map[string]any)
		labels := m["Labels"].(map[string]any)
		if hc["CgroupParent"] != slice || hc["Memory"] != float64(2048<<20) || hc["MemorySwap"] != float64(2048<<20) {
			t.Fatalf("container %d host config %v", i, hc)
		}
		if labels["takt.job"] != "20261203-110335-c353bbf2" || labels["takt.attempt"] != "1" {
			t.Fatalf("container %d labels %v", i, labels)
		}
	}
	if hc := created[0]["HostConfig"].(map[string]any); hc["ShmSize"] != float64(64<<20) || created[0]["Labels"].(map[string]any)["app"] != "bench" {
		t.Fatalf("lost what the client asked: %v", created[0])
	}
	if nets := f.got("/networks/create"); len(nets) != 1 || nets[0]["Labels"].(map[string]any)["takt.job"] != "20261203-110335-c353bbf2" {
		t.Fatalf("networks %v", nets)
	}
	if got := d.cgroupDir(); got != filepath.Join(cgroupRoot, "takt.slice", ContainersSlice, slice) {
		t.Fatalf("cgroup %q", got)
	}

	sockDir := d.dir
	d.close()
	if len(*removed) != 1 || (*removed)[0] != "20261203-110335-c353bbf2-r1" {
		t.Fatalf("removed %v", *removed)
	}
	// Its slice, empty now, goes too, rather than stay active for good.
	if len(stoppedSlices) != 1 || stoppedSlices[0] != slice {
		t.Fatalf("stopped slices %v", stoppedSlices)
	}
	if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

// A container that asks for less than the job's cap keeps it; one that
// asks for none gets the job's; `docker update` can't raise it.
func TestHereDockerCapsMemoryAtTheJobs(t *testing.T) {
	d := &hereDocker{memMB: 1024}
	hc := map[string]any{"Memory": json.Number("268435456")}
	d.capMemory(hc)
	if hc["Memory"] != int64(256<<20) || hc["MemorySwap"] != int64(256<<20) {
		t.Fatalf("smaller %v", hc)
	}
	hc = map[string]any{}
	d.capMemory(hc)
	if hc["Memory"] != int64(1024<<20) || hc["MemorySwap"] != int64(1024<<20) {
		t.Fatalf("none %v", hc)
	}
	up := map[string]any{"Memory": json.Number("17179869184"), "MemorySwap": json.Number("-1")}
	d.capUpdate(up)
	if up["Memory"] != int64(1024<<20) || up["MemorySwap"] != int64(1024<<20) {
		t.Fatalf("update %v", up)
	}
	up = map[string]any{"CpuShares": json.Number("512")}
	d.capUpdate(up)
	if _, ok := up["Memory"]; ok {
		t.Fatalf("an update of other things got a memory cap: %v", up)
	}
	uncapped := &hereDocker{}
	hc = map[string]any{}
	uncapped.capMemory(hc)
	if len(hc) != 0 {
		t.Fatalf("a job without a cap capped its container: %v", hc)
	}
}

// docker attach and exec take the connection over: what the client sends
// after reaches the container, its end of input included.
func TestHereDockerPassesAnAttachOnBothWays(t *testing.T) {
	d, _, _ := startTestHereDocker(t, ExecRequest{JobID: "j", MemMB: 512})
	defer d.close()
	conn, err := net.Dial("unix", d.sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "POST /v1.47/containers/abc/attach?stream=1&stdin=1&stdout=1 HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("response %v %v", resp, err)
	}
	_, _ = io.WriteString(conn, "hello")
	_ = conn.(*net.UnixConn).CloseWrite()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(br)
	if string(got) != "hello bye" {
		t.Fatalf("got %q", got)
	}
}

// A job that names its own Docker host or context keeps it, and is told
// its containers aren't contained.
func TestHereDockerLeavesAJobsOwnDockerHostAlone(t *testing.T) {
	f := startFakeDockerd(t)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("HOME", t.TempDir())
	old := hereDockerSock
	hereDockerSock = f.sock
	defer func() { hereDockerSock = old }()
	var out bytes.Buffer
	if d := startHereDocker(ExecRequest{JobID: "j", Env: []string{"DOCKER_HOST=tcp://build:2375"}}, "", &out); d != nil {
		d.close()
		t.Fatal("took over the job's own Docker host")
	}
	if !strings.Contains(out.String(), "outside its memory cap") {
		t.Fatalf("not said: %q", out.String())
	}
	home := os.Getenv("HOME")
	_ = os.MkdirAll(filepath.Join(home, ".docker"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte(`{"currentContext":"rootless"}`), 0o644)
	if d := startHereDocker(ExecRequest{JobID: "j"}, "", nil); d != nil {
		d.close()
		t.Fatal("took over a chosen Docker context")
	}
	_ = os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte(`{"currentContext":"default"}`), 0o644)
	d := startHereDocker(ExecRequest{JobID: "j"}, "", nil)
	if d == nil {
		t.Fatal("the default context isn't one of the person's own")
	}
	d.close()
	hereDockerSock = filepath.Join(t.TempDir(), "none.sock")
	if d := startHereDocker(ExecRequest{JobID: "j"}, "", nil); d != nil {
		d.close()
		t.Fatal("an endpoint with no daemon behind it")
	}
}

// Exec hands a --here job its endpoint.
func TestExecGivesAHereJobItsDockerEndpoint(t *testing.T) {
	d, _, removed := startTestHereDocker(t, ExecRequest{JobID: "probe", MemMB: 512})
	d.close() // only for the fakes; Exec starts its own
	*removed = nil
	oldScopes := systemdScopes
	systemdScopes = func() bool { return false }
	defer func() { systemdScopes = oldScopes }()
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: "docker-env-test", Command: `echo "host=$DOCKER_HOST"`, WorkDir: t.TempDir(), MemMB: 512}, &out)
	if res.ExitCode != 0 || !strings.Contains(out.String(), "host=unix://") || !strings.Contains(out.String(), "takt-docker-") {
		t.Fatalf("got %+v: %q", res, out.String())
	}
	if len(*removed) != 0 {
		t.Fatalf("a job that made no container had some removed: %v", *removed)
	}
}

// A real --here job on this machine's Docker: its container starts in the
// job's slice with its labels and cap, and is gone once the job is
// cancelled. It starts a container, so it runs only when asked for.
func TestHereDockerOnARealDaemon(t *testing.T) {
	if os.Getenv("TAKT_REAL_DOCKER_TEST") == "" {
		t.Skip("set TAKT_REAL_DOCKER_TEST=1 to start a container on this machine's Docker")
	}
	job := fmt.Sprintf("heredocker-live-%d", time.Now().UnixNano())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	log := &lockedWriter{w: &out}
	done := make(chan ExecResult, 1)
	go func() {
		done <- Exec(ctx, ExecRequest{JobID: job, Command: "docker run --rm alpine sleep 60", WorkDir: t.TempDir(), MemMB: 512}, log)
	}()
	label := "label=takt.job=" + sanitizeUnit(job)
	var id string
	for deadline := time.Now().Add(60 * time.Second); id == "" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		id, _ = docker(context.Background(), "ps", "-q", "--filter", label)
	}
	if id == "" {
		cancel()
		<-done
		t.Fatalf("no labelled container: %s", out.String())
	}
	info, err := docker(context.Background(), "inspect", "--format", "{{.HostConfig.CgroupParent}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}}", id)
	t.Logf("container %s: %s", id, info)
	want := fmt.Sprintf("%s %d %d", jobContainersSlice(job, 0), 512<<20, 512<<20)
	if hereDockerCgroupParent() == "" {
		want = fmt.Sprintf(" %d %d", 512<<20, 512<<20)
	}
	if err != nil || info != want {
		cancel()
		<-done
		t.Fatalf("container %s: %q, want %q (%v)", id, info, want, err)
	}
	if cg := filepath.Join(cgroupRoot, "takt.slice", ContainersSlice, jobContainersSlice(job, 0)); hereDockerCgroupParent() != "" && !isDirPath(cg) {
		t.Errorf("no cgroup %s", cg)
	}
	// What `takt cancel` has the worker do: stop the attempt, then its context.
	stopped := time.Now()
	_ = StopAttempt(job, 0)
	cancel()
	<-done
	if took := time.Since(stopped); took > 20*time.Second {
		t.Errorf("the job took %s to stop", took)
	}
	if left, _ := docker(context.Background(), "ps", "-aq", "--filter", label); left != "" {
		t.Fatalf("containers left after cancel: %s", left)
	}
	log.mu.Lock()
	t.Logf("job log: %s", out.String())
	log.mu.Unlock()
}

// An endpoint a killed worker left behind goes; a running job's stays.
func TestSweepHereDockerDirsKeepsOnlyLiveEndpoints(t *testing.T) {
	tmp := t.TempDir()
	dead := filepath.Join(tmp, "takt-docker-dead")
	_ = os.Mkdir(dead, 0o711)
	ln, err := net.Listen("unix", filepath.Join(dead, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close() // the socket file stays, with no one listening
	empty := filepath.Join(tmp, "takt-docker-empty")
	_ = os.Mkdir(empty, 0o711)
	live := filepath.Join(tmp, "takt-docker-live")
	_ = os.Mkdir(live, 0o711)
	ln, err = net.Listen("unix", filepath.Join(live, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	other := filepath.Join(tmp, "something-else")
	_ = os.Mkdir(other, 0o755)
	sweepHereDockerDirs(tmp)
	for _, d := range []string{dead, empty} {
		if isDirPath(d) {
			t.Errorf("%s left", d)
		}
	}
	for _, d := range []string{live, other} {
		if !isDirPath(d) {
			t.Errorf("%s removed", d)
		}
	}
}

func currentUserForTest(t *testing.T) *user.User {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip("no current user:", err)
	}
	return u
}

// execWithFakeContainers runs command as a --here job whose containers'
// slice is a fake cgroup using usedMB, with kills processes killed in it.
func execWithFakeContainers(t *testing.T, job string, usedMB, kills int, command string) (ExecResult, string, []string) {
	t.Helper()
	d, _, removed := startTestHereDocker(t, ExecRequest{JobID: "probe", MemMB: 512})
	d.close()
	*removed = nil
	fastOOMPoll(t)
	root := t.TempDir()
	oldRoot, oldScopes, oldDir := cgroupRoot, systemdScopes, jobCgroupDir
	cgroupRoot = root
	systemdScopes = func() bool { return false }
	scope := fakeCgroup(t, filepath.Join(root, "scope"), 0)
	jobCgroupDir = func(string, string) string { return scope }
	t.Cleanup(func() { cgroupRoot, systemdScopes, jobCgroupDir = oldRoot, oldScopes, oldDir })
	slice := fakeCgroup(t, filepath.Join(root, "takt.slice", ContainersSlice, jobContainersSlice(job, 0)), kills)
	if err := os.WriteFile(filepath.Join(slice, "memory.current"), []byte(fmt.Sprint(usedMB<<20)), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{JobID: job, Command: command, WorkDir: t.TempDir(), MemMB: 512}, &out)
	return res, out.String(), *removed
}

// The job's containers count toward its cap: over it together, the job
// and its containers are stopped as a cap hit.
func TestExecStopsAJobWhoseContainersTakeItOverItsCap(t *testing.T) {
	start := time.Now()
	res, out, removed := execWithFakeContainers(t, "over-cap", 700, 0, "sleep 20")
	if res.ExitCode != 137 || !strings.HasPrefix(res.FailReason, "killed: memory cap 512M reached (the job and its containers used") || res.PeakMemMB < 700 {
		t.Fatalf("got %+v: %s", res, out)
	}
	if time.Since(start) > 15*time.Second || len(removed) == 0 {
		t.Fatalf("not stopped (removed %v): %s", removed, out)
	}
}

func TestExecCountsItsContainersMemory(t *testing.T) {
	res, out, _ := execWithFakeContainers(t, "under-cap", 300, 0, "sleep 2.5")
	if res.ExitCode != 0 || res.PeakMemMB < 300 {
		t.Fatalf("got %+v: %s", res, out)
	}
}

// A container killed at its cap stops the whole job, as one of its own
// processes would.
func TestExecStopsTheJobWhenItsContainerIsKilledAtItsCap(t *testing.T) {
	res, out, removed := execWithFakeContainers(t, "container-oom", 100, 1, "sleep 20")
	if res.ExitCode != 137 || res.OOMKills != 1 || !strings.HasPrefix(res.FailReason, "killed: memory cap 512M reached") || len(removed) == 0 {
		t.Fatalf("got %+v (removed %v): %s", res, removed, out)
	}
}

// A job's containers count toward its use once one started in its slice.
func TestHereDockerSaysWhenItsContainersAreCounted(t *testing.T) {
	var none *hereDocker
	d := &hereDocker{slice: jobContainersSlice("j", 0)}
	unsliced := &hereDocker{}
	if none.counted() || d.counted() {
		t.Fatal("counted before any container started")
	}
	d.containContainer(map[string]any{})
	unsliced.containContainer(map[string]any{})
	if !d.counted() || unsliced.counted() {
		t.Fatalf("in its slice %v, in Docker's own cgroup %v", d.counted(), unsliced.counted())
	}
}

func TestUserCanUseSocketByOwnerOrGroup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	me := currentUserForTest(t)
	_ = os.Chmod(p, 0o660)
	if !userCanUseSocket(me, p) {
		t.Fatal("the owner can't use it")
	}
	_ = os.Chmod(p, 0o000)
	if userCanUseSocket(me, p) {
		t.Fatal("no one may use a socket open to none")
	}
}
