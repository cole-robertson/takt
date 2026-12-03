package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A --here job that runs `docker run` (a benchmark harness, a script that
// starts a database) does its work in containers the Docker daemon starts,
// not in the job's scope: they had no memory cap, sat beside the person's
// session where systemd-oomd never looked first, and `takt cancel` left
// them running. So a --here job on Linux talks to Docker through a socket
// of its own (DOCKER_HOST), which the worker passes on to the daemon and
// where it changes only what a container is created with:
//
//   - its cgroup parent: a slice of the job's own in takt-containers.slice
//     (takt-containers-<attempt>.slice), so systemd-oomd stops it before
//     any agent session and takt.slice's cap holds it, and the worker can
//     read what the job's containers use together;
//   - a memory cap no bigger than the job's, with no swap beyond it;
//   - the labels takt.job and takt.attempt, by which the worker removes
//     them when the job ends, is cancelled or is reaped.
//
// The job's containers count toward its measured use, and the job is
// stopped as at its cap when it and its containers together use more than
// it reserved. What doesn't go through DOCKER_HOST isn't contained: a
// client given another host or context, podman and nerdctl, and the work
// of an image build, which the daemon runs in its own processes.

// hereDockerSock is the daemon socket a --here job's Docker clients reach,
// when the worker's own environment names none; tests replace it.
var hereDockerSock = "/var/run/docker.sock"

// hereDockerCgroupParent is the slice a --here job's containers go in, ""
// when the daemon can't use one (containerCgroupParent); tests replace it.
var hereDockerCgroupParent = containerCgroupParent

// hereDocker is a --here job's own Docker endpoint.
type hereDocker struct {
	dir      string // holds the socket
	sock     string
	upstream string
	ln       net.Listener
	allowed  map[int]bool // the uids that may connect
	job      string       // takt.job label: the sanitized job id
	attempt  int
	memMB    int
	slice    string // the containers' cgroup parent, "" for Docker's own
	out      io.Writer
	created  atomic.Int32

	mu    sync.Mutex
	conns map[net.Conn]bool
	wg    sync.WaitGroup
}

// startHereDocker gives a --here job its own Docker endpoint, or returns
// nil (and says why in out, when it matters) where it can't: not Linux, no
// daemon socket here, or the job already names a Docker host or context of
// its own.
func startHereDocker(req ExecRequest, runAs string, out io.Writer) *hereDocker {
	if req.JobID == "" {
		return nil
	}
	upstream := hereDockerSock
	if h := os.Getenv("DOCKER_HOST"); h != "" {
		p, ok := strings.CutPrefix(h, "unix://")
		if !ok {
			return nil // a remote daemon: its containers aren't this machine's
		}
		upstream = p
	}
	if st, err := os.Stat(upstream); err != nil || st.Mode()&os.ModeSocket == 0 {
		return nil
	}
	for _, kv := range req.Env {
		if strings.HasPrefix(kv, "DOCKER_HOST=") || strings.HasPrefix(kv, "DOCKER_CONTEXT=") {
			say(out, "takt: this job names its own Docker host or context, so its containers run outside its memory cap and aren't stopped with it")
			return nil
		}
	}
	allowed := map[int]bool{0: true, os.Getuid(): true}
	if runAs != "" {
		u, err := user.Lookup(runAs)
		if err != nil {
			return nil
		}
		// The endpoint gives no one Docker who hasn't it already.
		if !userCanUseSocket(u, upstream) {
			return nil
		}
		uid, _ := strconv.Atoi(u.Uid)
		allowed[uid] = true
		if ctx := dockerContextOf(u.HomeDir); ctx != "" {
			say(out, fmt.Sprintf("takt: %s's Docker context is %s, so this job's containers run outside its memory cap and aren't stopped with it", runAs, ctx))
			return nil
		}
	} else if home, err := os.UserHomeDir(); err == nil {
		if ctx := dockerContextOf(home); ctx != "" {
			say(out, fmt.Sprintf("takt: the Docker context is %s, so this job's containers run outside its memory cap and aren't stopped with it", ctx))
			return nil
		}
	}
	sweepHereDockerDirs(os.TempDir())
	dir, err := os.MkdirTemp("", "takt-docker-")
	if err != nil {
		return nil
	}
	// The person the job runs as reaches the socket; who may use it is
	// checked on each connection (allowed).
	_ = os.Chmod(dir, 0o711)
	sock := filepath.Join(dir, "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil
	}
	_ = os.Chmod(sock, 0o666)
	slice := ""
	if parent := hereDockerCgroupParent(); parent != "" {
		slice = jobContainersSlice(req.JobID, req.Attempt)
	}
	d := &hereDocker{
		dir: dir, sock: sock, upstream: upstream, ln: ln, allowed: allowed,
		job: sanitizeUnit(req.JobID), attempt: req.Attempt, memMB: req.MemMB,
		slice: slice, out: out, conns: map[net.Conn]bool{},
	}
	d.wg.Add(1)
	go d.serve()
	return d
}

// sweepHereDockerDirs removes the endpoints in tmp that a worker killed
// mid-job left behind: this user's, with no one listening on the socket.
// A running job's endpoint answers and stays.
func sweepHereDockerDirs(tmp string) {
	dirs, _ := filepath.Glob(filepath.Join(tmp, "takt-docker-*"))
	for _, dir := range dirs {
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() {
			continue
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Getuid() {
			continue
		}
		c, err := net.DialTimeout("unix", filepath.Join(dir, "docker.sock"), time.Second)
		if err == nil {
			_ = c.Close()
			continue
		}
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
			_ = os.RemoveAll(dir)
		}
	}
}

func say(out io.Writer, line string) {
	if out != nil {
		fmt.Fprintln(out, line)
	}
}

// jobContainersSlice is the slice a --here job attempt's containers start
// in: by systemd's dash naming, in takt-containers.slice. A dash in the
// attempt's own name would nest it deeper, so they become underscores.
func jobContainersSlice(jobID string, attempt int) string {
	return strings.TrimSuffix(ContainersSlice, ".slice") + "-" + strings.ReplaceAll(AttemptKey(jobID, attempt), "-", "_") + ".slice"
}

// env is the job's variable that points its Docker clients here.
func (d *hereDocker) env() string { return "DOCKER_HOST=unix://" + d.sock }

// cgroupDir is the cgroup of the job's containers, "" when they have no
// slice of their own.
func (d *hereDocker) cgroupDir() string {
	if d == nil || d.slice == "" {
		return ""
	}
	return filepath.Join(cgroupRoot, "takt.slice", ContainersSlice, d.slice)
}

// counted says whether the job started containers whose memory and CPU
// count toward its own: in a slice of its own, which the worker reads.
func (d *hereDocker) counted() bool {
	return d != nil && d.slice != "" && d.created.Load() > 0
}

// stopContainers kills and removes every container the job created here,
// and the networks it made; it returns how many containers there were.
func (d *hereDocker) stopContainers() int {
	if d == nil {
		return 0
	}
	return removeLabelled(d.job, d.attempt)
}

// removeLabelled removes the containers and networks labelled with a job
// attempt, and says how many containers there were; tests replace it.
var removeLabelled = func(job string, attempt int) int {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	filter := []string{"--filter", "label=takt.job=" + job, "--filter", fmt.Sprintf("label=takt.attempt=%d", attempt)}
	ids, err := docker(ctx, append([]string{"ps", "-aq"}, filter...)...)
	n := len(strings.Fields(ids))
	if err == nil && n > 0 {
		_, _ = docker(ctx, append([]string{"rm", "-f", "-v"}, strings.Fields(ids)...)...)
	}
	_, _ = docker(ctx, append([]string{"network", "prune", "-f"}, filter...)...)
	return n
}

// close stops the endpoint and removes what the job left running in it.
func (d *hereDocker) close() {
	if d == nil {
		return
	}
	_ = d.ln.Close()
	d.mu.Lock()
	for c := range d.conns {
		_ = c.Close()
	}
	d.mu.Unlock()
	d.wg.Wait()
	_ = os.RemoveAll(d.dir)
	if d.created.Load() == 0 {
		return
	}
	if n := d.stopContainers(); n > 0 && d.out != nil {
		what := fmt.Sprintf("%d containers", n)
		if n == 1 {
			what = "1 container"
		}
		fmt.Fprintf(d.out, "takt: removed %s this job left behind\n", what)
	}
	// Docker makes the job's slice as its first container starts and
	// never removes it: an empty takt-containers-<attempt>.slice stayed
	// active for each job, a local fallback's too.
	if d.slice != "" {
		stopSlice(d.slice)
	}
}

// stopSlice stops a job's empty containers slice in the system manager,
// which the polkit rule of `takt machine setup-interactive` allows Takt's
// user (PolkitRule); without it, it fails at once and the slice stays.
// Tests replace it.
var stopSlice = func(slice string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "systemctl", "--no-ask-password", "stop", slice).Run()
}

func (d *hereDocker) track(c net.Conn, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if on {
		d.conns[c] = true
	} else {
		delete(d.conns, c)
	}
}

func (d *hereDocker) serve() {
	defer d.wg.Done()
	for {
		c, err := d.ln.Accept()
		if err != nil {
			return
		}
		if uid, ok := peerUID(c); !ok || !d.allowed[uid] {
			_ = c.Close()
			continue
		}
		d.track(c, true)
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			defer d.track(c, false)
			d.proxy(c)
		}()
	}
}

// peerUID is the uid of the process at the other end of a unix socket.
func peerUID(c net.Conn) (int, bool) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || cerr != nil {
		return 0, false
	}
	return int(cred.Uid), true
}

// proxy passes one client connection on to the daemon. Responses go back
// as they come; requests are read one by one so a container's creation
// can be changed, until one takes the connection over (attach, exec, a
// build session), after which both ways are copied as they are.
func (d *hereDocker) proxy(client net.Conn) {
	defer client.Close()
	up, err := net.Dial("unix", d.upstream)
	if err != nil {
		return
	}
	defer up.Close()
	back := make(chan struct{})
	go func() {
		_, _ = io.Copy(client, up)
		closeWrite(client)
		close(back)
	}()
	br := bufio.NewReader(client)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			break
		}
		if err := d.rewrite(req); err != nil {
			writeDockerError(client, err)
			break
		}
		if err := req.Write(up); err != nil {
			break
		}
		if hijacks(req) {
			_, _ = io.Copy(up, br)
			break
		}
	}
	closeWrite(up)
	<-back
}

func closeWrite(c net.Conn) {
	if uc, ok := c.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
}

// hijacks says whether the daemon takes the connection over for req: a
// client asks with Upgrade, and attach, exec start and build sessions do.
func hijacks(req *http.Request) bool {
	if req.Header.Get("Upgrade") != "" {
		return true
	}
	p := apiPath(req.URL.Path)
	return strings.HasSuffix(p, "/attach") || (strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/start")) || p == "/session" || p == "/grpc"
}

var apiVersion = regexp.MustCompile(`^/v[0-9][0-9.]*`)

// apiPath is an API path without its version: /containers/create.
func apiPath(p string) string { return apiVersion.ReplaceAllString(p, "") }

// rewrite changes what req creates, when it creates a container (or a
// network, or changes a container's memory): see hereDocker.
func (d *hereDocker) rewrite(req *http.Request) error {
	if req.Method != http.MethodPost {
		return nil
	}
	p := apiPath(req.URL.Path)
	var change func(map[string]any)
	switch {
	case p == "/containers/create":
		change = d.containContainer
	case p == "/networks/create":
		change = d.labelNetwork
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/update"):
		change = d.capUpdate
	default:
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, 64<<20))
	if err != nil {
		return err
	}
	_ = req.Body.Close()
	m := map[string]any{}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			return fmt.Errorf("takt: can't read the request to %s: %v", p, err)
		}
	}
	change(m)
	body, err = json.Marshal(m)
	if err != nil {
		return err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.TransferEncoding = nil
	req.Header.Del("Content-Length")
	req.Header.Set("Content-Type", "application/json")
	return nil
}

func (d *hereDocker) labels(m map[string]any) {
	l, _ := m["Labels"].(map[string]any)
	if l == nil {
		l = map[string]any{}
	}
	l["takt.job"] = d.job
	l["takt.attempt"] = strconv.Itoa(d.attempt)
	m["Labels"] = l
}

// containContainer puts a container being created in the job's slice,
// under its memory cap, with the job's labels.
func (d *hereDocker) containContainer(m map[string]any) {
	d.labels(m)
	hc, _ := m["HostConfig"].(map[string]any)
	if hc == nil {
		hc = map[string]any{}
	}
	if d.slice != "" {
		hc["CgroupParent"] = d.slice
	}
	d.capMemory(hc)
	m["HostConfig"] = hc
	if d.created.Add(1) == 1 && d.out != nil {
		where := "its own slice of " + ContainersSlice
		if d.slice == "" {
			where = "Docker's own cgroup (run `takt machine setup-interactive` once to give them " + ContainersSlice + ")"
		}
		capped := ""
		if d.memMB > 0 {
			capped = ", each capped at " + formatMemCap(d.memMB)
		}
		fmt.Fprintf(d.out, "takt: this job's containers run in %s%s, and are removed when it ends\n", where, capped)
	}
}

// capMemory caps a container's memory (in a create's HostConfig, or an
// update) at the job's, with no swap beyond it.
func (d *hereDocker) capMemory(m map[string]any) {
	if d.memMB <= 0 {
		return
	}
	limit := int64(d.memMB) << 20
	asked, _ := jsonInt(m["Memory"])
	if asked <= 0 || asked > limit {
		asked = limit
	}
	m["Memory"] = asked
	m["MemorySwap"] = asked
}

// capUpdate keeps `docker update` from raising a container's memory past
// the job's cap, or giving it swap.
func (d *hereDocker) capUpdate(m map[string]any) {
	_, memory := m["Memory"]
	_, swap := m["MemorySwap"]
	if memory || swap {
		d.capMemory(m)
	}
}

func (d *hereDocker) labelNetwork(m map[string]any) { d.labels(m) }

func jsonInt(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case float64:
		return int64(n), true
	}
	return 0, false
}

// writeDockerError answers a request Takt couldn't pass on, as the daemon
// answers one it refuses.
func writeDockerError(c net.Conn, err error) {
	body, _ := json.Marshal(map[string]string{"message": err.Error()})
	_, _ = fmt.Fprintf(c, "HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

// userCanUseSocket says whether u may connect to the socket at p itself:
// its owner, one of its group, or anyone when it is open to all.
func userCanUseSocket(u *user.User, p string) bool {
	st, err := os.Stat(p)
	if err != nil {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	mode := st.Mode().Perm()
	if mode&0o006 == 0o006 {
		return true
	}
	if u.Uid == strconv.Itoa(int(sys.Uid)) && mode&0o600 == 0o600 {
		return true
	}
	if mode&0o060 != 0o060 {
		return false
	}
	gid := strconv.Itoa(int(sys.Gid))
	if u.Gid == gid {
		return true
	}
	groups, err := u.GroupIds()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if g == gid {
			return true
		}
	}
	return false
}

// dockerContextOf is the Docker context the person whose home is home has
// chosen, "" for the default one or when Takt can't tell (a home the
// worker can't read).
func dockerContextOf(home string) string {
	if home == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".docker", "config.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		CurrentContext string `json:"currentContext"`
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.CurrentContext == "default" {
		return ""
	}
	return cfg.CurrentContext
}
