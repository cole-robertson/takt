package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// Windows jobs: each runs on a Takt worker of its own inside a fresh VM on
// a KVM host (worker/winephemeral.go), and the fleet's Windows image is
// built once and shared through the registry (worker/winkeep.go). This file
// is the coordinator's half: tokens good for one job, the build lease, the
// event log for failures, and running a job on its VM's worker.

// --- One-job tokens ---------------------------------------------------

// mintFor makes a token already bound to machine name, for one job's VM
// on host.
func (t *tokenStore) mintFor(name, job, host string) (string, error) {
	tok, err := t.mint()
	if err != nil {
		return "", err
	}
	h := hashToken(tok)
	t.mu.Lock()
	defer t.mu.Unlock()
	toks := t.load()
	for i := range toks {
		if toks[i].Hash == h {
			toks[i].Machine, toks[i].Job, toks[i].Host = name, job, host
		}
	}
	return tok, t.save(toks)
}

// ephemeralJob is the job a machine's one-job token is for, or "".
func (t *tokenStore) ephemeralJob(name string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.load() {
		if x.Machine == name && x.Job != "" && !x.Revoked {
			return x.Job
		}
	}
	return ""
}

// vmHost is the machine that runs the job VM whose worker is name, or "".
func (t *tokenStore) vmHost(name string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.load() {
		if x.Machine == name && x.Job != "" {
			return x.Host
		}
	}
	return ""
}

// jobVMs are the tokens of job VMs: each job attempt's VM this coordinator
// started and hasn't forgotten.
func (t *tokenStore) jobVMs() []joinToken {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []joinToken
	for _, x := range t.load() {
		if x.Job != "" && x.Machine != "" {
			out = append(out, x)
		}
	}
	return out
}

// drop forgets every token of a machine (a job's VM, gone with its job).
func (t *tokenStore) drop(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	toks := t.load()
	out := toks[:0]
	for _, x := range toks {
		if x.Machine != name {
			out = append(out, x)
		}
	}
	_ = t.save(out)
}

// winVMMachine names the worker in a job's VM: "win-<id>-r<attempt>".
func winVMMachine(j model.Job) string {
	id := j.ID
	if i := strings.LastIndex(id, "-"); i >= 0 {
		id = id[i+1:]
	}
	return fmt.Sprintf("win-%s-r%d", strings.ToLower(id), j.Attempt())
}

// winVMAttempt is the job attempt a job VM's worker name is for.
func winVMAttempt(name string) (int, bool) {
	i := strings.LastIndex(name, "-r")
	if !strings.HasPrefix(name, "win-") || i < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(name[i+2:])
	return n, err == nil && n >= 0
}

// --- Running a Windows job on its VM's worker -------------------------

// WinVMBootTimeout is how long a job's VM has to boot and dial in.
var WinVMBootTimeout = 6 * time.Minute

// windowsVMBinary is the Windows build the job's VM runs: the staged one
// for a canary job. ok is false when this coordinator has none, and the
// host's SSH runner takes the job instead.
func windowsVMBinary(canary bool) (string, bool) {
	if canary {
		p := filepath.Join(worker.CanaryStagingDir(), worker.WindowsBinary)
		_, err := os.Stat(p)
		return p, err == nil
	}
	p := filepath.Join(BinDir(), worker.WindowsBinary)
	_, err := os.Stat(p)
	return p, err == nil
}

// vmLinkURLs are where a VM on host reaches the coordinator: through
// QEMU's gateway when the host is this machine, else this machine's
// addresses.
func (c *Coordinator) vmLinkURLs(host model.Machine) []string {
	urls := c.linkURLs("")
	if host.SSHHost == "local" {
		c.mu.Lock()
		port := c.linkPort
		c.mu.Unlock()
		urls = append([]string{"https://" + net.JoinHostPort("10.0.2.2", port)}, urls...)
	}
	return urls
}

// runWindowsVMJob runs j on a worker of its own in a fresh VM on host. It
// reports false when it couldn't start that way and the caller should
// fall back to the host's SSH runner.
func (c *Coordinator) runWindowsVMJob(ctx context.Context, j model.Job, host model.Machine, req worker.ExecRequest, capMem int, logFile *os.File) bool {
	binary, ok := windowsVMBinary(j.Canary != "")
	if !ok {
		return false
	}
	name := winVMMachine(j)
	token, err := c.tokens.mintFor(name, j.ID, host.Name)
	if err != nil {
		return false
	}
	spec := worker.WinVMStart{Machine: name, JobID: j.ID, Attempt: j.Attempt(), Cores: req.Cores, MemMB: req.MemMB,
		URLs: c.vmLinkURLs(host), Pin: c.linkPin, Token: token, Interactive: req.Interactive, Owner: c.id,
		Setup: j.WindowsSetup, Env: j.WindowsEnv, Project: j.Project, Host: machineLabelFor(host), SetupFresh: j.NoCache}
	start := time.Now()
	// However the attempt ends (done, failed, cancelled, retried, sent back
	// to the queue), its VM goes and its worker is forgotten. A coordinator
	// restart ends it too: the VM goes now, and its token stays for the next
	// coordinator, which sends the job back to the queue (reattachRunningJobs).
	cleanup := func() {
		if c.isStopping() {
			c.stopWindowsVM(host, j.ID, j.Attempt())
			return
		}
		c.endWindowsVM(name, host.Name, j.ID, j.Attempt())
	}
	// Building the project's Windows image, which the first job of a
	// project on a host waits for, isn't the job's time: its timeout
	// counts from when its VM starts.
	budget := worker.WinSetupBudget(spec)
	if budget > 0 {
		j = c.setSetupSec(j, budget.Seconds(), "Windows image")
	}
	var started worker.WinVMStarted
	var setupErr *worker.WinSetupError
	linkLost := false // the start itself was cut off: the host's worker went away mid-start
	if host.SSHHost == "local" {
		spec.BinaryPath = binary
		sctx, cancel := context.WithTimeout(ctx, 5*time.Minute+budget)
		started, err = worker.StartWindowsVM(sctx, spec, logFile)
		cancel()
		errors.As(err, &setupErr)
	} else {
		body, _ := json.Marshal(spec)
		var stderr bytes.Buffer
		var code int
		code, err = c.hub.Exec(ctx, host.Name, []string{"windows-vm", "start"}, bytes.NewReader(body), logFile, &stderr)
		if err != nil && strings.Contains(err.Error(), "refused") {
			c.tokens.drop(name)
			if budget > 0 {
				c.setSetupSec(j, 0, "")
			}
			return false // a worker from before ephemeral VMs: its SSH runner takes the job
		}
		started = parseWinVMStarted(stderr.String())
		linkLost = err != nil
		if err == nil && code != 0 {
			err = errors.New(strings.TrimSpace(lastLines(withoutStartedLine(stderr.String()), 3)))
			if code == worker.WinSetupExitCode || code == worker.WinSetupCachedExitCode {
				msg := strings.TrimPrefix(err.Error(), "takt worker windows-vm start: ")
				setupErr = &worker.WinSetupError{Cached: code == worker.WinSetupCachedExitCode, Project: j.Project}
				err = errors.New(msg)
			}
		}
	}
	if budget > 0 {
		j = c.setSetupSec(j, started.SetupSec, "")
	}
	if setupErr != nil {
		cleanup()
		reason := err.Error()
		if !setupErr.Cached {
			_, _ = c.addEvent(host.Name, WorkerEvent{Kind: "windows-setup", Text: fmt.Sprintf(
				"%s on %s; its Windows jobs fail until takt.yml's windows or the Windows image changes (the log is job %s's)", reason, machineLabelFor(host), j.ID)})
		}
		c.finishJob(j.ID, model.StateFailed, 1, 0, 0, 0, reason, "", host)
		return true
	}
	if err != nil {
		cleanup()
		switch {
		case c.isStopping():
			// The coordinator is restarting: the next one sends the job back
			// to the queue, with nothing counted against the host.
		case linkLost && c.workerRestarted(host):
			c.backToQueueAfterRestart(j, host, logFile)
		default:
			c.handleInfraFailure(j, host, "Windows VM: "+err.Error(), 0)
		}
		return true
	}
	defer cleanup()
	if !c.waitLinked(ctx, name, WinVMBootTimeout) {
		if ctx.Err() == nil {
			c.handleInfraFailure(j, host, fmt.Sprintf("the Windows VM's worker didn't dial in within %s", WinVMBootTimeout), 0)
		}
		return true
	}
	vm, ok, _ := c.store.GetMachine(name)
	for i := 0; i < 20 && (!ok || vm.OS == ""); i++ {
		time.Sleep(250 * time.Millisecond)
		vm, ok, _ = c.store.GetMachine(name)
	}
	fmt.Fprintf(logFile, "takt: the Windows VM on %s is up after %.0fs (takt %s on Windows); running the job there\n", machineLabelFor(host), time.Since(start).Seconds()-started.SetupSec, vm.Version)
	if j.SnapshotRef != "" && j.RepoID != "" {
		if err := c.shipBundle(ctx, vm, j); err != nil {
			c.handleInfraFailure(j, host, "ship git bundle to the Windows VM: "+err.Error(), 0)
			return true
		}
		req.RemoteGitURL = ""
	}
	if j.Canary != "" {
		// The VM's worker is a fresh one: it needs the staged build too, as
		// the host did, or a canary job could never run on Windows.
		if err := c.fetchCanary(ctx, vm, j.Canary); err != nil {
			c.handleInfraFailure(j, host, "canary build on the Windows VM: "+err.Error(), 0)
			return true
		}
	}
	if err := c.remoteFor(vm).StartDetachedJob(ctx, req); err != nil {
		c.handleInfraFailure(j, host, "start on the Windows VM: "+err.Error(), 0)
		return true
	}
	_ = logFile.Close()
	c.attachAndFinish(j, vm, 0, capMem)
	return true
}

// WorkerRestartWait is how long a host whose link dropped mid-start has to
// come back as a restarted worker (an update) for the attempt to count as
// lost to Takt rather than to the host.
var WorkerRestartWait = 90 * time.Second

// workerRestarted says whether host's worker came back as another process
// after its link dropped: Takt updated or restarted it, so what it ran
// was lost to Takt itself, not to the machine.
func (c *Coordinator) workerRestarted(host model.Machine) bool {
	deadline := time.Now().Add(WorkerRestartWait)
	for {
		if m, ok, _ := c.store.GetMachine(host.Name); ok && m.Online && m.Version != "" && m.Version != host.Version {
			return true
		}
		if time.Now().After(deadline) || c.isStopping() {
			return false
		}
		time.Sleep(2 * time.Second)
	}
}

// backToQueueAfterRestart sends j back to the queue after Takt itself ended
// its attempt on host (a worker update cut off the build of its Windows
// image): a new attempt, with no failure counted against the host and no
// retry used, so the host may take it again.
func (c *Coordinator) backToQueueAfterRestart(j model.Job, host model.Machine, logFile *os.File) {
	c.mu.Lock()
	cur, ok, _ := c.store.GetJob(j.ID)
	if !ok || cur.State != model.StateRunning || cur.Attempt() != j.Attempt() {
		c.mu.Unlock()
		return
	}
	backToQueue(&cur)
	cur.SetupSec, cur.Step = 0, ""
	_ = c.store.SaveJob(cur)
	c.mu.Unlock()
	fmt.Fprintf(logFile, "\ntakt: %s's worker restarted (a Takt update) while starting this job's VM, so it went back to the queue\n", machineLabelFor(host))
	c.triggerTick()
}

// setSetupSec records how long j's project image took to build (or may
// take, while it builds), which its timeout doesn't count, and the step
// the dashboard shows meanwhile, and returns j with them.
func (c *Coordinator) setSetupSec(j model.Job, sec float64, step string) model.Job {
	j.SetupSec, j.Step = sec, step
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok, _ := c.store.GetJob(j.ID); ok && cur.State == model.StateRunning && cur.Attempt() == j.Attempt() {
		cur.SetupSec, cur.Step = sec, step
		_ = c.store.SaveJob(cur)
	}
	return j
}

// parseWinVMStarted reads what `takt worker windows-vm start` reported.
func parseWinVMStarted(stderr string) worker.WinVMStarted {
	var s worker.WinVMStarted
	for _, l := range strings.Split(stderr, "\n") {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(l), worker.WinVMStartedPrefix); ok {
			_ = json.Unmarshal([]byte(raw), &s)
		}
	}
	return s
}

func withoutStartedLine(stderr string) string {
	var keep []string
	for _, l := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), worker.WinVMStartedPrefix) {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// stopWindowsVM has host destroy the VM of a job's attempt and delete its
// disks.
func (c *Coordinator) stopWindowsVM(host model.Machine, jobID string, attempt int) {
	if c.stopWinVMFn != nil {
		c.stopWinVMFn(host, jobID, attempt)
		return
	}
	if host.SSHHost == "local" {
		worker.StopWindowsVM(jobID, attempt)
		return
	}
	if c.hub == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := c.hub.Exec(ctx, host.Name, []string{"windows-vm", "stop", jobID, strconv.Itoa(attempt)}, nil, nil, nil); err != nil {
		// Its reaper destroys it once the host answers: the attempt is over.
		fmt.Fprintf(os.Stderr, "takt: destroying job %s's Windows VM on %s: %v\n", jobID, host.Name, err)
	}
}

// endWindowsVM ends the VM of a job's attempt: its worker (name) is
// forgotten, its token stops working, and host (when known) destroys the
// VM and its overlay.
func (c *Coordinator) endWindowsVM(name, host, jobID string, attempt int) {
	c.tokens.drop(name)
	if c.hub != nil {
		c.hub.Drop(name)
	}
	_ = c.store.DeleteMachine(name)
	if host == "" {
		return // a token from before hosts were recorded: the host's reaper takes the VM
	}
	h, ok, _ := c.store.GetMachine(host)
	if !ok {
		return
	}
	c.stopWindowsVM(h, jobID, attempt)
}

// currentAttempt says whether attempt is the one job runs now.
func (c *Coordinator) currentAttempt(jobID string, attempt int) bool {
	j, ok, _ := c.store.GetJob(jobID)
	return ok && (j.State == model.StateRunning || j.State == model.StatePaused) && j.Attempt() == attempt
}

// reconcileWindowsVMs ends every job VM whose attempt isn't its job's
// current running one (a coordinator restart, a retry elsewhere, or a
// cleanup that never ran left it behind), and forgets their workers. It
// sees only this coordinator's VMs: those it minted tokens for and whose
// workers joined it. A VM no token names any more is its host's reaper's.
func (c *Coordinator) reconcileWindowsVMs() {
	for _, t := range c.tokens.jobVMs() {
		attempt, ok := winVMAttempt(t.Machine)
		if !ok || !c.currentAttempt(t.Job, attempt) {
			c.endWindowsVM(t.Machine, t.Host, t.Job, attempt)
		}
	}
	machines, err := c.store.ListMachines()
	if err != nil {
		return
	}
	for _, m := range machines {
		if m.EphemeralJob == "" {
			continue
		}
		if attempt, ok := winVMAttempt(m.Name); ok && c.currentAttempt(m.EphemeralJob, attempt) {
			continue
		}
		c.endWindowsVM(m.Name, "", m.EphemeralJob, 0)
	}
}

// lostWindowsVMAttempt ends the attempt of j that ran in a Windows VM when
// the coordinator stopped: the coordinator drove it (booting the VM,
// shipping the checkout, attaching to its worker), so nothing can pick it
// up again. Its VM goes, and j goes back to the queue on a new attempt
// with no retry counted, as when its machine is stopped.
func (c *Coordinator) lostWindowsVMAttempt(j model.Job) {
	c.endWindowsVM(winVMMachine(j), j.Machine, j.ID, j.Attempt())
	c.mu.Lock()
	cur, ok, _ := c.store.GetJob(j.ID)
	if !ok || cur.State != model.StateRunning || cur.Attempt() != j.Attempt() {
		c.mu.Unlock()
		return
	}
	host := cur.Machine
	backToQueue(&cur)
	err := c.store.SaveJob(cur)
	c.mu.Unlock()
	if err != nil {
		return
	}
	if f, err := os.OpenFile(j.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintf(f, "\ntakt: the coordinator restarted while this job's Windows VM on %s ran it, so it went back to the queue\n", host)
		_ = f.Close()
	}
	_ = os.Remove(attachOffsetPath(j.LogPath))
	fmt.Fprintf(os.Stderr, "takt: job %s's Windows VM on %s ended with the coordinator's restart; it went back to the queue\n", j.ID, host)
	c.triggerTick()
}

// --- The Windows image's build lease -----------------------------------

// winLease is who builds the image of one architecture.
type winLease struct {
	Format  int       `json:"format"`
	Holder  string    `json:"holder,omitempty"`
	Updated time.Time `json:"updated"`
	Detail  string    `json:"detail,omitempty"`
	Percent int       `json:"percent,omitempty"`
	// Local: the registry can't hold the image, so each host builds its own.
	Local bool `json:"local,omitempty"`
}

// WinLeaseStale is how long a leaseholder may go silent before another
// host may build instead.
var WinLeaseStale = 15 * time.Minute

type winLeases struct {
	mu   sync.Mutex
	path string
	all  map[string]*winLease // by architecture
}

func (c *Coordinator) leases() *winLeases {
	c.winOnce.Do(func() {
		c.win = &winLeases{path: filepath.Join(c.stateDir, "windows-image.json"), all: map[string]*winLease{}}
		if raw, err := os.ReadFile(c.win.path); err == nil {
			_ = json.Unmarshal(raw, &c.win.all)
		}
	})
	return c.win
}

func (l *winLeases) save() {
	raw, _ := json.MarshalIndent(l.all, "", "  ")
	tmp := l.path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, l.path)
	}
}

// localMachineName is the name the coordinator's own machine runs as.
func (c *Coordinator) localMachineName() string {
	ms, _ := c.store.ListMachines()
	for _, m := range ms {
		if m.SSHHost == "local" {
			return m.Name
		}
	}
	return "local"
}

// windowsImageLease answers a host about the Windows image (see
// worker.WinLeaseRequest): pull it, build it, wait for the leaseholder, or
// nothing at all for a machine someone stopped using.
func (c *Coordinator) windowsImageLease(from string, req worker.WinLeaseRequest, now time.Time) worker.WinLeaseReply {
	m, _, _ := c.store.GetMachine(from)
	local := m.SSHHost == "local"
	reply := func(r worker.WinLeaseReply) worker.WinLeaseReply {
		if local && (r.Action == "pull" || r.Share) {
			r.Registry = c.localRegistryAccess()
		}
		return r
	}
	l := c.leases()
	l.mu.Lock()
	defer l.mu.Unlock()
	lease := l.all[req.Arch]
	if lease == nil || lease.Format != req.Format {
		lease = &winLease{Format: req.Format}
		l.all[req.Arch] = lease
	}
	defer l.save()
	tag := worker.WinImageTag(req.Format, req.Arch)
	switch req.Op {
	case "ask":
		if m.Paused() {
			return worker.WinLeaseReply{Action: "stop", Why: "stopped"}
		}
		if !m.WindowsVMsOn() {
			return worker.WinLeaseReply{Action: "stop", Why: "Windows VMs are off"}
		}
		if c.registry != nil && c.registry.HasTag(worker.WinImageRepo, tag) {
			return reply(worker.WinLeaseReply{Action: "pull", Tag: tag})
		}
		if req.PullOnly {
			// A Windows host only pulls: it waits for a KVM host's build.
			switch {
			case c.registry == nil || lease.Local:
				return worker.WinLeaseReply{Action: "wait", Why: "the coordinator's registry can't hold it, and a Windows host can't build it (a Linux host with KVM builds it)"}
			case lease.Holder != "" && lease.Holder != from && now.Sub(lease.Updated) < WinLeaseStale:
				return worker.WinLeaseReply{Action: "wait", Holder: lease.Holder, Detail: lease.Detail, Percent: lease.Percent}
			}
			return worker.WinLeaseReply{Action: "wait", Why: "no Linux host with KVM and Windows VMs on has built it yet; one builds it and shares it"}
		}
		if lease.Local {
			return worker.WinLeaseReply{Action: "build"}
		}
		if lease.Holder != "" && lease.Holder != from && now.Sub(lease.Updated) < WinLeaseStale {
			return worker.WinLeaseReply{Action: "wait", Holder: lease.Holder, Detail: lease.Detail, Percent: lease.Percent}
		}
		lease.Holder, lease.Updated, lease.Detail, lease.Percent = from, now, "", 0
		return worker.WinLeaseReply{Action: "build"}
	case "progress":
		if !m.WindowsVMsOn() {
			return worker.WinLeaseReply{Action: "stop", Why: "Windows VMs are off"}
		}
		if lease.Holder == "" || lease.Holder == from || now.Sub(lease.Updated) >= WinLeaseStale {
			lease.Holder, lease.Updated, lease.Detail, lease.Percent = from, now, req.Detail, req.Percent
		}
		return worker.WinLeaseReply{Action: "ok"}
	case "share":
		if c.registry == nil {
			lease.Local = true
			return worker.WinLeaseReply{Action: "ok", Why: "the coordinator has no registry"}
		}
		if !c.registry.Fits(uint64(max(req.Size, 0))) {
			lease.Local = true
			return worker.WinLeaseReply{Action: "ok", Why: "its registry's disk would go under its free-space reserve"}
		}
		lease.Holder, lease.Updated = from, now
		return reply(worker.WinLeaseReply{Action: "ok", Share: true})
	case "done", "failed":
		if lease.Holder == from {
			lease.Holder, lease.Detail, lease.Percent = "", "", 0
		}
		return worker.WinLeaseReply{Action: "ok"}
	case "ready":
		_ = c.store.DismissEventsOf(from, "image")
		return worker.WinLeaseReply{Action: "ok"}
	case "project":
		// A project's Windows image: pull it when another host shared it,
		// else build it, and share it after when another host could use it.
		if req.Key == "" {
			return worker.WinLeaseReply{Action: "build"}
		}
		if c.registry != nil && c.registry.HasTag(worker.WinProjectRepo(req.Key), worker.WinProjectTag(req.Key, req.Arch)) {
			return reply(worker.WinLeaseReply{Action: "pull", Tag: worker.WinProjectTag(req.Key, req.Arch)})
		}
		return worker.WinLeaseReply{Action: "build", Share: c.registry != nil && c.windowsVMHosts(from) > 0}
	case "project-share":
		switch {
		case c.registry == nil:
			return worker.WinLeaseReply{Action: "ok", Why: "the coordinator has no registry"}
		case !c.registry.Fits(uint64(max(req.Size, 0))):
			return worker.WinLeaseReply{Action: "ok", Why: "its registry's disk would go under its free-space reserve"}
		}
		return reply(worker.WinLeaseReply{Action: "ok", Share: true})
	}
	return worker.WinLeaseReply{Action: "ok"}
}

// windowsVMHosts counts the machines other than from that have Windows
// VMs on: the hosts a project's Windows image is worth sharing with.
func (c *Coordinator) windowsVMHosts(from string) int {
	ms, _ := c.store.ListMachines()
	n := 0
	for _, m := range ms {
		if m.Name != from && m.EphemeralJob == "" && m.WindowsVMsOn() && !m.Paused() {
			n++
		}
	}
	return n
}

// --- Events -------------------------------------------------------------

// WorkerEvent is what a worker reports for the event log (POST /worker/event).
type WorkerEvent struct {
	Machine   string    `json:"machine,omitempty"` // filled in from the worker's token
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	At        time.Time `json:"at,omitempty"`
	Retryable bool      `json:"retryable,omitempty"`
}

func (c *Coordinator) addEvent(from string, e WorkerEvent) (int64, error) {
	if e.Kind == "" || e.Text == "" {
		return 0, errors.New("an event needs a kind and a text")
	}
	if len(e.Text) > 500 {
		e.Text = e.Text[:500]
	}
	from = c.hostName(from) // a job VM's worker reports for the machine that runs it
	id, err := c.store.AddEvent(model.Event{Machine: from, Kind: e.Kind, Text: e.Text, At: e.At, Retryable: e.Retryable || e.Kind == "image"})
	if err == nil {
		fmt.Fprintf(os.Stderr, "takt: %s: %s\n", from, e.Text)
		c.triggerTick()
	}
	return id, err
}

// retryEvent starts an event's work again on its machine now and hides it.
func (c *Coordinator) retryEvent(id int64) error {
	e, ok, err := c.store.GetEvent(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no event %d", id)
	}
	if !e.Retryable || e.Kind != "image" {
		return fmt.Errorf("event %d can't be retried", id)
	}
	m, ok, _ := c.store.GetMachine(e.Machine)
	switch {
	case ok && m.SSHHost == "local":
		go func() { _ = worker.RetryWindowsImage() }()
	case ok && m.Link:
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		code, err := c.hub.Exec(ctx, e.Machine, []string{"windows-image", "retry"}, nil, nil, nil)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("%s couldn't start the retry", e.Machine)
		}
	default:
		return fmt.Errorf("%s isn't connected", e.Machine)
	}
	_ = c.store.DismissEventsOf(e.Machine, e.Kind)
	c.triggerTick()
	return nil
}

// addWindowsRoutes registers the routes workers use for their Windows
// image and events, on the client API (the coordinator's socket, and the
// joined machines' HTTPS with their token).
func (c *Coordinator) addWindowsRoutes(mux *http.ServeMux) {
	from := func(r *http.Request) string {
		if m := clientMachine(r); m != "" {
			return m
		}
		return c.localMachineName()
	}
	mux.HandleFunc("POST /windows-image", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Takt-Version", model.BuildVersion)
		var req worker.WinLeaseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Arch == "" {
			http.Error(w, "a lease request needs an op and an arch", http.StatusBadRequest)
			return
		}
		writeJSON(w, c.windowsImageLease(from(r), req, time.Now()), nil)
	})
	mux.HandleFunc("POST /worker/event", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Takt-Version", model.BuildVersion)
		var e WorkerEvent
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			http.Error(w, "bad event", http.StatusBadRequest)
			return
		}
		id, err := c.addEvent(from(r), e)
		writeJSON(w, map[string]any{"id": id}, err)
	})
}

// keepLocalWindowsImage gets the coordinator's own machine its Windows
// image, as a worker service does on the others.
func (c *Coordinator) keepLocalWindowsImage(ctx context.Context) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return
	}
	worker.KeepWindowsImage(ctx)
}
