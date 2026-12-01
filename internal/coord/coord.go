package coord

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"takt.now/takt/internal/link"
	"takt.now/takt/internal/power"
	"takt.now/takt/internal/registry"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/sched"
	"takt.now/takt/internal/store"
	"takt.now/takt/internal/worker"
)

const (
	CooldownPeriod      = 2 * time.Minute
	HeartbeatInterval   = 2 * time.Second
	OfflineThreshold    = 12 * time.Second
	OfflineRetryBase    = 3 * time.Second
	OfflineRetryMax     = 15 * time.Second
	DefaultTimeout      = 3600
	TelemetryHistoryCap = 48
)

var defaultInfraPatterns = []string{
	"invalid session id",
	"condition was not met",
	"SessionNotCreatedError",
	"Chrome failed to start",
	"Connection reset by peer",
	"SSH_AUTH_SOCK",
}

type Config struct {
	StateDir          string
	HeartbeatInterval time.Duration                                                     // Optional override (default 5s)
	OfflineThreshold  time.Duration                                                     // Optional override (default 12s)
	ProbeFn           func(ctx context.Context, m model.Machine) (model.Machine, error) // Optional test hook
	// ReapInterval is how often each worker is swept for job processes the
	// coordinator no longer runs. Zero means ReapInterval outside tests and
	// off inside them (so a test never stops this machine's real jobs);
	// negative turns it off.
	ReapInterval time.Duration
	// ReapFn replaces the sweep of one machine (test hook).
	ReapFn func(ctx context.Context, m model.Machine, keep []string, grace time.Duration) ([]string, error)
	// InteractiveFn replaces applying Interactive mode on a machine's worker (test hook).
	InteractiveFn func(ctx context.Context, m model.Machine, on bool) error
	// CapabilitiesFn replaces telling a machine's worker its settings (test hook).
	CapabilitiesFn func(ctx context.Context, m model.Machine, caps worker.Capabilities) error
}

const (
	// ReapInterval is how often workers are swept for orphaned job processes.
	ReapInterval = time.Minute
	// ReapGrace keeps the reaper away from attempts younger than this, so a
	// job dispatched after the sweep's snapshot of running jobs is never hit.
	ReapGrace = 2 * time.Minute
)

// DefaultStateDir is Takt's state directory on this OS (TAKT_STATE_DIR
// moves it); see internal/paths.
func DefaultStateDir() string { return paths.StateDir() }

func SocketPath(stateDir string) string {
	if stateDir == "" {
		stateDir = DefaultStateDir()
	}
	return filepath.Join(stateDir, "coord.sock")
}

type Coordinator struct {
	capabilitiesSends sync.Map   // machine name -> *sync.Mutex: one settings send at a time
	win               *winLeases // the Windows image's build lease (windows.go)
	winOnce           sync.Once
	stateDir          string
	id                string // CoordinatorID: names the jobs this coordinator starts, so its reaper stops only those
	logsDir           string
	store             *store.Store
	hub               *link.Hub
	tokens            *tokenStore
	linkCert          tls.Certificate
	linkPin           string
	linkPort          string
	registry          *registry.Server
	registryToken     string                  // jobs on the coordinator's own machine use it
	wokeAt            map[string]time.Time    // when Takt last sent a machine a wake packet
	lastBusy          map[string]time.Time    // when a machine last ran a job, for auto-sleep
	sleepFn           func(name string) error // tests replace Sleep and Wake in the power tick
	wakeFn            func(ctx context.Context, name string) (time.Duration, error)
	mu                sync.Mutex
	held              map[string]string    // job -> why it waits for a machine being woken, from the last tick
	wakeSince         map[string]time.Time // when Takt began waking an asleep machine for work
	cancels           map[string]context.CancelFunc
	runDone           map[string]chan struct{}                            // job attempt -> closed when the goroutine running it returns
	requeueing        map[string]string                                   // job -> why it waits: its stopped machine is still ending its last run
	stopFn            func(m model.Machine, jobID string)                 // tests replace stopping a job on a worker
	stopWinVMFn       func(host model.Machine, jobID string, attempt int) // tests replace destroying a Windows job's VM
	waiters           map[string][]chan model.Job
	attached          map[string][]string // primaryJobID -> attachedJobIDs
	sealedSecrets     map[string]map[string]string
	interactiveFn     func(ctx context.Context, m model.Machine, on bool) error // tests replace applying Interactive mode on a machine
	capabilitiesFn    func(ctx context.Context, m model.Machine, caps worker.Capabilities) error
	draining          bool
	stopping          bool
	startedAt         time.Time
	heartbeatInterval time.Duration
	offlineThreshold  time.Duration
	probeFn           func(ctx context.Context, m model.Machine) (model.Machine, error)
	reapInterval      time.Duration
	reapFn            func(ctx context.Context, m model.Machine, keep []string, grace time.Duration) ([]string, error)
	hbState           map[string]*machineHeartbeat
	telemetryLatest   map[string]*model.MachineTelemetry
	telemetryHist     map[string][]model.TelemetryPoint
	tickCh            chan struct{}
	stopCh            chan struct{}
}

type machineHeartbeat struct {
	lastSeen     time.Time
	missed       int
	nextRetryAt  time.Time
	retryBackoff time.Duration
	probing      bool
}

func New(cfg Config) (*Coordinator, error) {
	if cfg.StateDir == "" {
		cfg.StateDir = DefaultStateDir()
	}
	logsDir := filepath.Join(cfg.StateDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(cfg.StateDir, "takt.db"))
	if err != nil {
		return nil, err
	}
	hbInterval := cfg.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = HeartbeatInterval
	}
	offThresh := cfg.OfflineThreshold
	if offThresh <= 0 {
		offThresh = OfflineThreshold
	}
	c := &Coordinator{
		stateDir:          cfg.StateDir,
		id:                CoordinatorID(cfg.StateDir),
		logsDir:           logsDir,
		store:             st,
		cancels:           map[string]context.CancelFunc{},
		runDone:           map[string]chan struct{}{},
		requeueing:        map[string]string{},
		waiters:           map[string][]chan model.Job{},
		attached:          map[string][]string{},
		sealedSecrets:     map[string]map[string]string{},
		startedAt:         time.Now(),
		heartbeatInterval: hbInterval,
		offlineThreshold:  offThresh,
		probeFn:           cfg.ProbeFn,
		reapInterval:      reapInterval(cfg.ReapInterval),
		reapFn:            cfg.ReapFn,
		interactiveFn:     cfg.InteractiveFn,
		capabilitiesFn:    cfg.CapabilitiesFn,
		hbState:           map[string]*machineHeartbeat{},
		telemetryLatest:   map[string]*model.MachineTelemetry{},
		telemetryHist:     map[string][]model.TelemetryPoint{},
		tickCh:            make(chan struct{}, 1),
		stopCh:            make(chan struct{}),
	}
	// Ensure local machine exists on startup.
	local := worker.Probe("local", "local")
	c.recordTelemetry(local)
	local.Telemetry = nil
	local.History = nil
	if existing, ok, _ := st.GetMachine("local"); ok {
		local.Constraints = existing.Constraints
		local.LastSuccessAt = existing.LastSuccessAt
		local.PausedSince = existing.PausedSince
	}
	_ = st.UpsertMachine(local)
	c.loadSealed()
	c.tokens = &tokenStore{path: filepath.Join(cfg.StateDir, "tokens.json")}
	c.hub = &link.Hub{Auth: c.tokens.auth, OnConnect: c.linkConnected, OnDisconnect: c.linkDisconnected}
	if cert, pin, err := link.LoadOrCreateCert(cfg.StateDir); err == nil {
		c.linkCert, c.linkPin = cert, pin
	} else {
		fmt.Fprintf(os.Stderr, "takt: no certificate for worker links: %v\n", err)
	}
	c.setUpRegistry(cfg.StateDir)
	return c, nil
}

func (c *Coordinator) recordTelemetry(m model.Machine) {
	pt := model.TelemetryPoint{
		TS:     time.Now().UnixMilli(),
		MemPSI: m.MemPSI,
	}
	if m.MemTotalMB > 0 {
		used := m.MemTotalMB - m.MemAvailMB
		if used < 0 {
			used = 0
		}
		pt.MemUsedPct = float64(used) / float64(m.MemTotalMB) * 100.0
	}
	if m.Telemetry != nil {
		pt.CPUUser = m.Telemetry.CPUUserPct
		pt.CPUSys = m.Telemetry.CPUSysPct
		pt.DiskReadBPS = m.Telemetry.DiskReadBPS
		pt.DiskWriteBPS = m.Telemetry.DiskWriteBPS
		pt.NetRxBPS = m.Telemetry.NetRxBPS
		pt.NetTxBPS = m.Telemetry.NetTxBPS
	} else {
		pt.CPUUser = m.CPUUsePct
	}
	if len(m.GPUs) > 0 {
		pt.GPUUtil = float64(m.GPUs[0].UtilPct)
		if m.GPUs[0].MemMB > 0 {
			pt.GPUVramPct = float64(m.GPUs[0].MemUsedMB) / float64(m.GPUs[0].MemMB) * 100.0
		}
	}

	c.mu.Lock()
	if m.Telemetry != nil {
		cp := *m.Telemetry
		c.telemetryLatest[m.Name] = &cp
	}
	h := append(c.telemetryHist[m.Name], pt)
	if len(h) > TelemetryHistoryCap {
		h = h[len(h)-TelemetryHistoryCap:]
	}
	c.telemetryHist[m.Name] = h
	c.mu.Unlock()
}

func (c *Coordinator) Close() {
	c.mu.Lock()
	c.stopping = true
	cancels := make([]context.CancelFunc, 0, len(c.cancels))
	for _, fn := range c.cancels {
		cancels = append(cancels, fn)
	}
	c.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	close(c.stopCh)
	_ = c.store.Close()
}

func (c *Coordinator) isStopping() bool {
	c.mu.Lock()
	s := c.stopping
	c.mu.Unlock()
	return s
}

func useLocalDetached() bool {
	if os.Getenv("TAKT_WORKER_BIN") != "" {
		return true
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return !strings.HasSuffix(exe, ".test")
}

// reattachRunningJobs resumes log streaming and result collection for any jobs
// left in StateRunning across a coordinator restart, and adopts any active local
// Takt scopes whose DB state was prematurely cleared.
func (c *Coordinator) reattachRunningJobs() {
	reattached := map[string]bool{}
	if running, err := c.store.ListJobsByStates(model.StateRunning); err == nil {
		for _, j := range running {
			if c.tokens.ephemeralJob(winVMMachine(j)) == j.ID {
				// It ran in a Windows VM this coordinator drove: lost.
				reattached[j.ID] = true
				go c.lostWindowsVMAttempt(j)
				continue
			}
			m, ok, _ := c.store.GetMachine(j.Machine)
			if !ok {
				continue
			}
			offset := readAttachOffset(j.LogPath)
			capMem := j.Needs.MemMB
			if j.ReservedMemMB > capMem {
				capMem = j.ReservedMemMB
			}
			if capMem <= 0 {
				capMem = sched.DefaultMemMB
			}
			reattached[j.ID] = true
			go c.attachAndFinish(j, m, offset, capMem)
		}
	}

	// Adopt any still-active local systemd job scopes that were orphaned by an earlier restart.
	if local, ok, _ := c.store.GetMachine("local"); ok {
		for _, sc := range worker.ActiveLocalJobScopes() {
			if reattached[sc.JobID] {
				continue
			}
			j, found, _ := c.store.GetJob(sc.JobID)
			if !found || j.State == model.StateCancelled || worker.AttemptFinished(sc.JobID, sc.Attempt) || sc.Attempt < j.Attempt() {
				// A finished attempt's scope only holds what it left behind,
				// and an earlier attempt was replaced (its machine was
				// stopped, or it is being retried): the reaper stops both.
				continue
			}
			j.State = model.StateRunning
			j.Machine = "local"
			if j.Retries = sc.Attempt - j.Requeues; j.Retries < 0 {
				j.Requeues, j.Retries = sc.Attempt, 0
			}
			j.EndedAt = time.Time{}
			j.Reason = ""
			j.WasteCause = ""
			_ = c.store.SaveJob(j)
			offset := readAttachOffset(j.LogPath)
			capMem := j.Needs.MemMB
			if j.ReservedMemMB > capMem {
				capMem = j.ReservedMemMB
			}
			if capMem <= 0 {
				capMem = sched.DefaultMemMB
			}
			reattached[j.ID] = true
			go c.attachAndFinish(j, local, offset, capMem)
		}
	}
}

// CoordinatorID names the coordinator whose state is stateDir. It is made
// once and kept in the state directory, so it survives restarts and
// deploys, and differs for every other coordinator on the machine (a test
// or staged one with a state directory of its own). Jobs carry it to their
// worker; the reaper stops only the jobs its own coordinator started. An
// empty id (the state directory is unwritable) leaves that check to the
// worker's runtime directories alone.
func CoordinatorID(stateDir string) string {
	path := filepath.Join(stateDir, "coordinator-id")
	if raw, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(raw)); id != "" {
			return id
		}
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	id := hex.EncodeToString(b)
	if err := os.WriteFile(path, []byte(id+"\n"), 0o600); err != nil {
		return ""
	}
	return id
}

func reapInterval(configured time.Duration) time.Duration {
	if configured != 0 {
		return configured
	}
	if strings.HasSuffix(os.Args[0], ".test") {
		return -1
	}
	return ReapInterval
}

// reapAllMachines asks every online machine to stop job attempts the
// coordinator no longer considers running there: cancelled or failed-fast
// jobs whose stop never reached the worker, attempts left behind when a job
// failed over to another machine, and daemons a finished job left in its
// scope once FinishedKeep has passed. The keep list is every attempt of a job that is not terminal,
// which includes everything reattachRunningJobs adopted (it runs first).
// FinishedKeep is how long the reaper leaves a finished job's leftovers alone.
var FinishedKeep = 6 * time.Hour

func (c *Coordinator) reapAllMachines() {
	machines, err := c.store.ListMachines()
	if err != nil {
		return
	}
	live, err := c.store.ListJobsByStates(model.StateQueued, model.StateRunning, model.StatePaused)
	if err != nil {
		return // never sweep without knowing what runs
	}
	// Daemons a job that ended normally left behind (a shared Postgres a
	// --here CI started for its siblings) live for FinishedKeep, so jobs
	// still using them aren't cut off; cancelled and lost jobs go at once.
	if done, err := c.store.ListJobsEndedSince(time.Now().Add(-FinishedKeep), model.StateDone, model.StateFailed); err == nil {
		live = append(live, done...)
	}
	keep := map[string][]string{}
	for _, j := range live {
		if j.Machine != "" {
			keep[j.Machine] = append(keep[j.Machine], worker.AttemptKey(j.ID, j.Attempt()))
		}
	}
	var wg sync.WaitGroup
	for _, m := range machines {
		// A Windows job's VM runs only its job, kept under its host's name,
		// and goes with it: never reap there.
		if !m.Online || m.EphemeralJob != "" {
			continue
		}
		m := m
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var reaped []string
			var err error
			switch {
			case c.reapFn != nil:
				reaped, err = c.reapFn(ctx, m, keep[m.Name], ReapGrace)
			case m.SSHHost == "local":
				set := map[string]bool{}
				for _, k := range keep[m.Name] {
					set[k] = true
				}
				reaped = worker.Reap(set, ReapGrace, c.id).Reaped
			default:
				var res worker.ReapResult
				res, err = c.remoteFor(m).ReapJobs(ctx, keep[m.Name], ReapGrace, c.id)
				reaped = res.Reaped
			}
			if err == nil && len(reaped) > 0 {
				fmt.Fprintf(os.Stderr, "takt: reaped orphaned job attempts on %s: %s\n", m.Name, strings.Join(reaped, ", "))
			}
		}()
	}
	wg.Wait()
}

func (c *Coordinator) triggerTick() {
	select {
	case c.tickCh <- struct{}{}:
	default:
	}
}

// StartLoops runs the background scheduler, reattaches running jobs, and starts the machine prober.
func (c *Coordinator) StartLoops() {
	c.migrateCapabilities()
	c.reattachRunningJobs()
	// Job VMs a restart or an attempt's end left behind go now, not at the
	// reaper's first round.
	go c.reconcileWindowsVMs()
	go c.applyLocalInteractive()
	go c.applyLocalCapabilities()
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-c.stopCh:
				return
			case <-c.tickCh:
				c.scheduleTick()
			case <-t.C:
				c.scheduleTick()
			}
		}
	}()
	if c.reapInterval > 0 {
		go func() {
			t := time.NewTicker(c.reapInterval)
			defer t.Stop()
			for {
				select {
				case <-c.stopCh:
					return
				case <-t.C:
					c.reapAllMachines()
					c.reconcileWindowsVMs()
				}
			}
		}()
	}
	go func() {
		t := time.NewTicker(c.heartbeatInterval)
		defer t.Stop()
		c.probeAllMachines()
		for {
			select {
			case <-c.stopCh:
				return
			case <-t.C:
				c.probeAllMachines()
			}
		}
	}()
}

func (c *Coordinator) probeAllMachines() {
	machines, err := c.store.ListMachines()
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, m := range machines {
		m := m
		if m.SSHHost == "local" {
			c.storeLocalProbe(m, worker.Probe(m.Name, "local"))
			continue
		}

		c.mu.Lock()
		hb, ok := c.hbState[m.Name]
		if !ok {
			ls := m.LastProbeAt
			if ls.IsZero() {
				ls = time.Now()
			}
			hb = &machineHeartbeat{lastSeen: ls, retryBackoff: OfflineRetryBase}
			c.hbState[m.Name] = hb
		}
		if hb.probing {
			c.mu.Unlock()
			continue
		}
		now := time.Now()
		if !m.Online && !hb.nextRetryAt.IsZero() && now.Before(hb.nextRetryAt) {
			c.mu.Unlock()
			continue
		}
		hb.probing = true
		c.mu.Unlock()

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				c.mu.Lock()
				if st, ok := c.hbState[m.Name]; ok {
					st.probing = false
				}
				c.mu.Unlock()
			}()
			c.probeRemoteMachine(m)
		}()
	}
	wg.Wait()
	c.triggerTick()
}

// ProbeTimeout bounds one heartbeat probe. Reaching the host is bounded much
// tighter by the SSH dial and keepalive timeouts (4 s); this only caps how
// long a reachable but busy worker may take to print its numbers.
const ProbeTimeout = 15 * time.Second

func (c *Coordinator) probeRemoteMachine(m model.Machine) { _ = c.probeRemote(m, false) }

// probeRemote probes a joined machine and records what it found, or that
// it didn't answer; fresh has it detect its power settings again.
func (c *Coordinator) probeRemote(m model.Machine, fresh bool) error {
	probeTimeout := ProbeTimeout
	if c.heartbeatInterval < 2*time.Second && c.heartbeatInterval < probeTimeout {
		probeTimeout = c.heartbeatInterval
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	var updated model.Machine
	var err error
	if c.probeFn != nil {
		updated, err = c.probeFn(ctx, m)
	} else {
		updated, err = c.remoteFor(m).Probe(ctx, fresh)
	}
	cancel()

	now := time.Now()
	if err == nil {
		c.mu.Lock()
		if hb, ok := c.hbState[m.Name]; ok {
			hb.lastSeen = now
			hb.missed = 0
			hb.nextRetryAt = time.Time{}
			hb.retryBackoff = OfflineRetryBase
		}
		c.mu.Unlock()

		c.recordTelemetry(updated)
		updated.Telemetry = nil
		updated.History = nil
		updated.Constraints = m.Constraints
		updated.LastSuccessAt = m.LastSuccessAt
		updated.ConsecInfra = m.ConsecInfra
		updated.CooldownUntil = m.CooldownUntil
		updated.ShutDownAt = m.ShutDownAt
		if updated.Power != nil && m.Power != nil && !power.PlausibleMAC(updated.Power.MAC) && power.PlausibleMAC(m.Power.MAC) {
			// A probe taken while the machine went to sleep can report a
			// placeholder address; keep the one a wake packet reaches.
			updated.Power.MAC, updated.Power.Iface, updated.Power.Broadcast = m.Power.MAC, m.Power.Iface, m.Power.Broadcast
		}
		if cur, ok, _ := c.store.GetMachine(m.Name); ok {
			keepCoordinatorFields(&updated, cur)
		}
		decided := settleCapabilities(&updated)
		updated.Online = true
		updated.OfflineSince = time.Time{}
		updated.LastProbeAt = now
		_ = c.store.UpsertMachine(updated)
		if decided {
			go c.applyCapabilities(m.Name, false) // decided by this probe: tell it now
		}
		return nil
	}

	if m.Link && c.hub.Connected(m.Name) {
		// Its link is up, so it is reachable, only slow to answer (busy).
		// Keep its last numbers and never call it offline.
		return err
	}

	// Heartbeat failed: mark offline after 2 missed heartbeats or OfflineThreshold without answer.
	c.mu.Lock()
	hb := c.hbState[m.Name]
	hb.missed++
	goOffline := !m.Online || hb.missed >= 2 || now.Sub(hb.lastSeen) >= c.offlineThreshold
	if !m.Online {
		// Short capped backoff while offline (3s -> 6s -> 12s -> 15s max) so resume/reboot recovers fast.
		backoff := hb.retryBackoff
		if backoff <= 0 {
			backoff = OfflineRetryBase
		}
		if c.heartbeatInterval < backoff {
			backoff = c.heartbeatInterval
		}
		hb.nextRetryAt = now.Add(backoff)
		if hb.retryBackoff < OfflineRetryMax {
			hb.retryBackoff *= 2
			if hb.retryBackoff > OfflineRetryMax {
				hb.retryBackoff = OfflineRetryMax
			}
		}
	}
	c.mu.Unlock()

	if !goOffline {
		return err
	}

	wasOnline := m.Online
	// This copy of m was read before the probe; keep what changed meanwhile
	// (a machine marked asleep while the probe ran stays asleep).
	if cur, ok, _ := c.store.GetMachine(m.Name); ok {
		keepCoordinatorFields(&m, cur)
		m.ShutDownAt = cur.ShutDownAt
	}
	m.Online = false
	if m.OfflineSince.IsZero() {
		m.OfflineSince = now
	}
	m.LastProbeAt = now
	_ = c.store.UpsertMachine(m)

	if wasOnline {
		c.failRunningJobsOnOfflineMachine(m)
	}
	return err
}

// storeLocalProbe records a probe of the coordinator's own machine.
func (c *Coordinator) storeLocalProbe(m, updated model.Machine) {
	c.recordTelemetry(updated)
	updated.Telemetry = nil
	updated.History = nil
	updated.Constraints = m.Constraints
	updated.LastSuccessAt = m.LastSuccessAt
	updated.ConsecInfra = m.ConsecInfra
	updated.CooldownUntil = m.CooldownUntil
	updated.ShutDownAt = m.ShutDownAt
	if updated.Power != nil && m.Power != nil && !power.PlausibleMAC(updated.Power.MAC) && power.PlausibleMAC(m.Power.MAC) {
		// A probe taken while the machine went to sleep can report a
		// placeholder address; keep the one a wake packet reaches.
		updated.Power.MAC, updated.Power.Iface, updated.Power.Broadcast = m.Power.MAC, m.Power.Iface, m.Power.Broadcast
	}
	if cur, ok, _ := c.store.GetMachine(m.Name); ok {
		keepCoordinatorFields(&updated, cur)
	}
	decided := settleCapabilities(&updated)
	if updated.Version == "" {
		updated.Version = m.Version
	}
	updated.Online = true
	updated.OfflineSince = time.Time{}
	_ = c.store.UpsertMachine(updated)
	if decided {
		go c.applyCapabilities(m.Name, false) // in this process: decided by this probe
	}
}

// CheckAgain probes a machine now, detecting its power settings afresh
// (someone just installed the polkit rule or turned Wake-on-LAN on), and
// returns it as status shows it.
func (c *Coordinator) CheckAgain(name string) (model.MachineStatus, error) {
	m, err := c.resolveMachine(name)
	if err != nil {
		return model.MachineStatus{}, err
	}
	if m.SSHHost == "local" {
		c.storeLocalProbe(m, worker.ProbeWith(m.Name, "local", true))
	} else {
		if !m.Online {
			return model.MachineStatus{}, fmt.Errorf("%s is %s; check again once it is back", m.Name, m.MachineState())
		}
		if err := c.probeRemote(m, true); err != nil {
			return model.MachineStatus{}, fmt.Errorf("checking %s: %w", m.Name, err)
		}
	}
	st, err := c.Status()
	if err != nil {
		return model.MachineStatus{}, err
	}
	for _, ms := range st.Machines {
		if ms.Name == m.Name {
			return ms, nil
		}
	}
	return model.MachineStatus{}, fmt.Errorf("no machine named %q", name)
}

func (c *Coordinator) failRunningJobsOnOfflineMachine(m model.Machine) {
	if m.Link {
		// Its jobs keep running on the worker; their attach loops reattach when
		// it reconnects, or retry them after LinkReattachWait.
		return
	}
	running, err := c.store.ListJobsByStates(model.StateRunning)
	if err != nil {
		return
	}
	for _, j := range running {
		if j.Machine != m.Name {
			continue
		}
		c.mu.Lock()
		if cancel, ok := c.cancels[j.ID]; ok {
			cancel()
			delete(c.cancels, j.ID)
		}
		c.mu.Unlock()
		c.handleInfraFailure(j, m, "worker "+m.Name+" went offline", 0)
	}
}

// Submit registers a job, handling supersede and in-flight dedupe.
func (c *Coordinator) Submit(j model.Job) (model.Job, error) {
	now := time.Now()
	if j.ID == "" {
		j.ID = newJobID()
	}
	if j.Kind == "" {
		j.Kind = normalizeKind(j.Command)
	}
	if err := placeByNeeds(&j); err != nil {
		return j, err
	}
	// Needs left at 0 mean "size me": sched.EffectiveNeeds learns them from
	// history or uses its defaults. Filling them in here made every unsized
	// job look like an explicit 1 core / 512M ask.
	if j.TimeoutSec <= 0 {
		j.TimeoutSec = DefaultTimeout
	}
	if j.Priority < model.PriorityShip {
		j.Preemptible = true
	}
	if j.DedupeKey == "" && j.Command != "" && j.GitCommit != "" {
		feats := strings.Join(j.Needs.Features, ",")
		envs := strings.Join(j.Env, "\x01")
		key := j.Command + "\x00" + j.GitCommit + "\x00" + j.PrepareCmd + "\x00" + j.Canary + "\x00" + feats + "\x00" + envs
		if j.WindowsDeclared() { // another Windows image is another run
			key += "\x00" + j.WindowsSetup + "\x00" + strings.Join(j.WindowsEnv, "\x01")
		}
		sum := sha256.Sum256([]byte(key))
		j.DedupeKey = hex.EncodeToString(sum[:8])
	}
	if machines, err := c.store.ListMachines(); err == nil {
		// A job nothing can ever run is refused, not queued forever.
		if why := RefuseImpossible(machines, j); why != "" {
			return j, errors.New(why)
		}
		if why := sched.RefuseOversized(machines, j); why != "" {
			return j, errors.New(why)
		}
	}
	j.CreatedAt = now
	j.State = model.StateQueued
	j.LogPath = filepath.Join(c.logsDir, j.ID+".log")

	sealedCopy := j.SealedSecrets
	j.SealedSecrets = nil // Never persist ciphertext or secrets in SQLite.

	c.mu.Lock()
	if len(sealedCopy) > 0 {
		if err := c.keepSealedLocked(j.ID, sealedCopy); err != nil {
			// Still runs if the coordinator stays up; a restart would fail it loudly.
			fmt.Fprintf(os.Stderr, "takt: could not keep job %s's sealed secrets across a restart: %v\n", j.ID, err)
		}
	}
	active, _ := c.store.ListJobsByStates(model.StateQueued, model.StateRunning)

	// 1. Supersede older jobs with the same supersede key.
	for _, act := range sched.SupersedeTargets(j, active) {
		c.cancelLocked(act.JobID, act.Reason, "superseded")
	}

	// 2. Check in-flight deduplication.
	if dup, ok := sched.FindInFlightDuplicate(j, active); ok {
		j.AttachedTo = dup.ID
		j.State = dup.State
		j.Machine, j.VM = dup.Machine, dup.VM
		j.LogPath = dup.LogPath
		j.Reason = "attached to in-flight job " + dup.ID
		_ = c.store.SaveJob(j)
		c.attached[dup.ID] = append(c.attached[dup.ID], j.ID)
		c.mu.Unlock()
		return j, nil
	}

	if err := c.store.SaveJob(j); err != nil {
		c.mu.Unlock()
		return model.Job{}, err
	}
	c.mu.Unlock()

	c.triggerTick()
	return j, nil
}

func (c *Coordinator) scheduleTick() {
	c.mu.Lock()
	if c.draining {
		c.mu.Unlock()
		return
	}
	machines, err := c.store.ListMachines()
	if err != nil {
		c.mu.Unlock()
		return
	}
	running, _ := c.store.ListJobsByStates(model.StateRunning)
	queued, _ := c.store.ListJobsByStates(model.StateQueued)
	history, _ := c.store.LoadHistoryStats()
	warm, _ := c.store.WarmImages()

	// Enforce timeouts from original StartedAt and drop running non-detached orphans across restarts.
	var activeRunning []model.Job
	for _, r := range running {
		if d := r.Deadline(); !d.IsZero() && time.Now().After(d) {
			c.cancelLocked(r.ID, fmt.Sprintf("timeout after %ds", r.TimeoutSec), "infra")
			continue
		}
		if !r.Detached && r.SubmitterPID > 0 && !processAlive(r.SubmitterPID) && time.Since(r.StartedAt) > 5*time.Second {
			c.cancelLocked(r.ID, fmt.Sprintf("orphan: submitter pid %d exited", r.SubmitterPID), "cancelled")
			continue
		}
		activeRunning = append(activeRunning, r)
	}
	running = activeRunning

	// Filter out attached duplicates, orphaned queued jobs whose submitter died, and --after waiters.
	var realQueued []model.Job
	for _, j := range queued {
		if j.AttachedTo != "" {
			continue
		}
		if _, ok := c.requeueing[j.ID]; ok {
			continue // its stopped machine is still ending the last run
		}
		if !j.Detached {
			if j.SubmitterPID > 0 && !processAlive(j.SubmitterPID) {
				j.State = model.StateCancelled
				j.Reason = fmt.Sprintf("orphan: submitter pid %d exited", j.SubmitterPID)
				j.WasteCause = "cancelled"
				j.EndedAt = time.Now()
				_ = c.store.SaveJob(j)
				c.notifyWaitersLocked(j)
				continue
			}
			// For queued non-detached jobs without a local SubmitterPID (e.g. MCP/remote HTTP),
			// keep them across a 2-minute startup grace period so waiters can reconnect after restart.
			if j.SubmitterPID <= 0 && time.Since(c.startedAt) >= 2*time.Minute && time.Since(j.CreatedAt) >= 2*time.Minute && len(c.waiters[j.ID]) == 0 {
				j.State = model.StateCancelled
				j.Reason = "orphan: waiter did not reconnect after restart grace period"
				j.WasteCause = "cancelled"
				j.EndedAt = time.Now()
				_ = c.store.SaveJob(j)
				c.notifyWaitersLocked(j)
				continue
			}
		}
		realQueued = append(realQueued, j)
	}

	now := time.Now()
	actions := sched.Plan(sched.Snapshot{
		Now:        now,
		Machines:   machines,
		Running:    running,
		Queued:     realQueued,
		History:    history,
		WakeGaveUp: c.wakeGaveUpLocked(now),
		WarmImages: warm,
	})

	machineByName := map[string]model.Machine{}
	for _, m := range machines {
		machineByName[m.Name] = m
	}

	var toLaunch []struct {
		job model.Job
		m   model.Machine
	}
	c.held = map[string]string{}
	for id, why := range c.requeueing {
		c.held[id] = why
	}
	for _, act := range actions {
		switch act.Kind {
		case sched.ActionWait:
			c.held[act.JobID] = act.Reason
		case sched.ActionStart:
			j, ok, _ := c.store.GetJob(act.JobID)
			if !ok || j.State != model.StateQueued {
				continue
			}
			if act.GrantedCores > 0 && act.GrantedCores < j.Needs.Cores {
				if j.AskedCores == 0 {
					j.AskedCores = j.Needs.Cores // asked again if it goes back to the queue
				}
				j.Needs.Cores = act.GrantedCores
			}
			if act.ClampMemMB > 0 {
				j.MemClampMB = act.ClampMemMB
				j.ClampNote = act.ClampNote
				fmt.Fprintf(os.Stderr, "takt: job %s clamped on %s: %s\n", j.ID, act.Machine, act.ClampNote)
			}
			j.State = model.StateRunning
			j.Machine = act.Machine
			j.VM = sched.VMKind(machineByName[act.Machine], j)
			j.StartedAt = now
			_ = c.store.SaveJob(j)
			toLaunch = append(toLaunch, struct {
				job model.Job
				m   model.Machine
			}{j, machineByName[act.Machine]})
		}
	}
	started := map[string]bool{}
	for _, l := range toLaunch {
		started[l.job.ID] = true
	}
	var unplaced []model.Job
	for _, j := range realQueued {
		if !started[j.ID] {
			unplaced = append(unplaced, j)
		}
	}
	c.powerTickLocked(machines, running, unplaced, history, now)
	c.mu.Unlock()

	for _, item := range toLaunch {
		go c.runJob(item.job, item.m)
	}
}

// MinOwnMemMB is the least a clamped job's own container is capped at.
const MinOwnMemMB = 512

func (c *Coordinator) runJob(j model.Job, m model.Machine) {
	defer c.trackRun(j)()
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.cancels[j.ID] = cancel
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		delete(c.cancels, j.ID)
		c.mu.Unlock()
	}()

	// A later attempt (an infra retry, or a run after its machine was
	// stopped) adds to the log: what ran before, and why it ran again,
	// stay readable. The attach offset counts only this attempt's output.
	logFlags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if j.Attempt() > 0 {
		logFlags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		_ = os.WriteFile(attachOffsetPath(j.LogPath), []byte("0"), 0o600)
	}
	logFile, err := os.OpenFile(j.LogPath, logFlags, 0o600)
	if err != nil {
		c.finishJob(j.ID, model.StateLost, 1, 0, 0, 0, "create log: "+err.Error(), "infra", m)
		return
	}
	defer logFile.Close()

	c.mu.Lock()
	var sealed string
	if sm, ok := c.sealedSecrets[j.ID]; ok {
		sealed = sm[m.Name]
	}
	c.mu.Unlock()

	if len(j.SecretNames) > 0 && sealed == "" {
		msg := fmt.Sprintf("secret %s missing after coordinator restart; resubmit", strings.Join(j.SecretNames, ", "))
		_, _ = fmt.Fprintln(logFile, "takt:", msg)
		c.finishJob(j.ID, model.StateLost, 1, 0, 0, 0, msg, "infra", m)
		return
	}

	history, _ := c.store.LoadHistoryStats()
	eff := sched.EffectiveNeeds(j, history)
	if eff.MemMB != j.ReservedMemMB || eff.Cores != j.ReservedCores {
		j.ReservedMemMB = eff.MemMB
		j.ReservedCores = eff.Cores
		_ = c.store.SaveJob(j)
	}
	capCores := j.Needs.Cores
	if capCores <= 0 {
		capCores = eff.Cores
	}
	// capMem is the job container's own cap; its sidecars get the rest of
	// the reservation (eff.SidecarMemMB).
	ownMem := eff.MemMB - eff.SidecarMemMB
	capMem := j.Needs.MemMB
	if ownMem > capMem {
		capMem = ownMem
	}
	if j.MemClampMB > 0 && capMem+eff.SidecarMemMB > j.MemClampMB {
		capMem = j.MemClampMB - eff.SidecarMemMB
		if capMem < MinOwnMemMB {
			capMem = MinOwnMemMB
		}
	}
	if j.ClampNote != "" {
		_, _ = fmt.Fprintln(logFile, "takt: "+j.ClampNote)
	}
	req := worker.ExecRequest{
		JobID:         j.ID,
		Attempt:       j.Attempt(),
		Command:       j.Command,
		WorkDir:       j.WorkDir,
		WorkSubdir:    j.WorkSubdir,
		Cores:         capCores,
		MemMB:         capMem,
		Features:      j.Needs.Features,
		SidecarMemMB:  sched.SidecarCapMB(j, history, eff.SidecarMemMB, capMem),
		Priority:      j.Priority,
		TimeoutSec:    j.TimeoutSec,
		Env:           append([]string(nil), j.Env...),
		SealedSecrets: sealed,
		RepoID:        j.RepoID,
		SnapshotRef:   j.SnapshotRef,
		BaseRef:       j.BaseRef,
		BaseBranch:    j.BaseBranch,
		PrepareCmd:    j.PrepareCmd,
		WindowsSetup:  j.WindowsSetup,
		WindowsEnv:    j.WindowsEnv,
		Project:       j.Project,
		Artifacts:     j.Artifacts,
		Container:     j.Container,
		CanaryVersion: j.Canary,
		Owner:         c.id,
		Interactive:   m.InteractiveMode(),
	}
	if j.RepoID != "" {
		req.RemoteGitURL = filepath.Join(c.stateDir, "repos", j.RepoID+".git")
	}
	if j.Canary != "" {
		// The staged build runs this job; without it the job must fail, never
		// quietly run the live build.
		if err := c.fetchCanary(ctx, m, j.Canary); err != nil {
			_, _ = fmt.Fprintf(logFile, "takt: canary build %s on %s: %v\n", j.Canary, m.Name, err)
			// Retried like any infrastructure failure: a worker reconnecting
			// after an update can't take the download for a moment, and
			// that's no verdict on the build. Past the retries it fails;
			// it never runs the live build.
			c.handleInfraFailure(j, m, "canary build unavailable: "+err.Error(), 0)
			return
		}
		_, _ = fmt.Fprintf(logFile, "takt: canary: this job runs with takt %s\n", j.Canary)
	}

	if sched.InWindowsVM(m, j) && c.runWindowsVMJob(ctx, j, m, req, capMem, logFile) {
		return // ran on a worker of its own in its VM; else the host's SSH runner takes it
	}

	if m.SSHHost == "local" {
		req = c.withRegistry(req)
		if worker.IsJobScopeActive(j.ID, j.Attempt()) {
			// Scope is already running (never start a second copy); adopt and attach.
			offset := readAttachOffset(j.LogPath)
			_ = logFile.Close()
			c.attachAndFinish(j, m, offset, capMem)
			return
		}
		if useLocalDetached() {
			if err := worker.StartDetached(req); err != nil {
				c.handleInfraFailure(j, m, "start detached local: "+err.Error(), 0)
				return
			}
			_ = logFile.Close()
			c.attachAndFinish(j, m, 0, capMem)
			return
		}
		res := worker.RunExec(ctx, req, logFile)
		c.completeJobExecution(ctx, j, m, res, capMem, logFile)
		return
	}

	if j.SnapshotRef != "" && j.RepoID != "" {
		shipStart := time.Now()
		if err := c.shipBundle(ctx, m, j); err != nil {
			c.handleInfraFailure(j, m, "ship git bundle: "+err.Error(), 0)
			return
		}
		j.ShipSec = time.Since(shipStart).Seconds()
		_ = c.store.SaveJob(j)
		// Remote worker fetches from its local mirror (already populated by shipBundleOverSSH).
		req.RemoteGitURL = ""
	}
	if err := c.remoteFor(m).StartDetachedJob(ctx, req); err != nil {
		c.handleInfraFailure(j, m, err.Error(), 0)
		return
	}
	_ = logFile.Close()
	c.attachAndFinish(j, m, 0, capMem)
}

// LinkReattachWait is how long a running job waits for its worker's link to
// come back before Takt treats the machine as failed.
var LinkReattachWait = 3 * time.Minute

// waitLinked waits until a machine's link is up again, up to max.
func (c *Coordinator) waitLinked(ctx context.Context, name string, max time.Duration) bool {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		if c.hub.Connected(name) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	return false
}

// countingWriter counts the job's own output as it reaches the log, and
// records how far it got (base+n) next to the log: a coordinator that
// restarts attaches again from there. The log's size can't serve, since it
// also holds Takt's notes ("the link to … dropped"), which the job never wrote.
type countingWriter struct {
	w    io.Writer
	n    int64
	base int64
	path string
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if c.path != "" && n > 0 {
		_ = os.WriteFile(c.path, []byte(strconv.FormatInt(c.base+c.n, 10)), 0o600)
	}
	return n, err
}

func attachOffsetPath(logPath string) string { return logPath + ".offset" }

// readAttachOffset is how much of a job's own output its log already has.
// A job attached before offsets were recorded falls back to the log's size.
func readAttachOffset(logPath string) int64 {
	if data, err := os.ReadFile(attachOffsetPath(logPath)); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			return n
		}
	}
	if st, err := os.Stat(logPath); err == nil {
		return st.Size()
	}
	return 0
}

func (c *Coordinator) attachAndFinish(j model.Job, m model.Machine, offset int64, capMem int) {
	defer c.trackRun(j)()
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline := j.Deadline(); !deadline.IsZero() {
		if time.Now().After(deadline) {
			c.stopOnWorker(m, j.ID)
			c.finishJob(j.ID, model.StateFailed, 124, 0, 0, 0, fmt.Sprintf("timeout after %ds", j.TimeoutSec), "infra", m)
			return
		}
		ctx, cancel = context.WithDeadline(context.Background(), deadline)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	c.mu.Lock()
	c.cancels[j.ID] = cancel
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		delete(c.cancels, j.ID)
		c.mu.Unlock()
	}()

	logFile, err := os.OpenFile(j.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		if !c.isStopping() {
			c.finishJob(j.ID, model.StateLost, 1, 0, 0, 0, "open log: "+err.Error(), "infra", m)
		}
		return
	}
	defer logFile.Close()

	var res worker.ExecResult
	if m.SSHHost == "local" {
		var ok bool
		res, ok = worker.Attach(ctx, j.ID, j.Attempt(), offset, &countingWriter{w: logFile, base: offset, path: attachOffsetPath(j.LogPath)})
		if !ok {
			if ctx.Err() == context.DeadlineExceeded && !c.isStopping() {
				c.stopOnWorker(m, j.ID)
				c.finishJob(j.ID, model.StateFailed, 124, 0, 0, 0, fmt.Sprintf("timeout after %ds", j.TimeoutSec), "infra", m)
			}
			// Context cancelled (coordinator shutting down for restart or job cancelled externally).
			return
		}
	} else {
		for {
			cw := &countingWriter{w: logFile, base: offset, path: attachOffsetPath(j.LogPath)}
			res = c.remoteFor(m).AttachJob(ctx, j.ID, j.Attempt(), offset, cw)
			offset += cw.n
			// A dropped link (the worker restarting to update, a network blip)
			// leaves the job running on the worker: attach again once the
			// worker is back, rather than run the job a second time elsewhere.
			if !m.Link || !strings.HasPrefix(res.InfraError, "link:") || ctx.Err() != nil || c.isStopping() {
				break
			}
			fmt.Fprintf(logFile, "\ntakt: the link to %s dropped (its worker may be restarting to update); the job keeps running there, and its output follows once it reconnects\n", c.hostOf(m).Name)
			if !c.waitLinked(ctx, m.Name, LinkReattachWait) {
				break
			}
		}
		if c.isStopping() {
			// Leave StateRunning in SQLite so the next coordinator reattaches on startup.
			return
		}
		if ctx.Err() == context.DeadlineExceeded {
			c.stopOnWorker(m, j.ID)
			c.finishJob(j.ID, model.StateFailed, 124, 0, 0, 0, fmt.Sprintf("timeout after %ds", j.TimeoutSec), "infra", m)
			return
		}
	}
	c.completeJobExecution(ctx, j, m, res, capMem, logFile)
}

func (c *Coordinator) stopOnWorker(m model.Machine, jobID string) {
	if m.SSHHost == "local" {
		_ = worker.Stop(jobID)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = c.remoteFor(m).StopJob(ctx, jobID)
		cancel()
	}
}

func (c *Coordinator) completeJobExecution(ctx context.Context, j model.Job, m model.Machine, res worker.ExecResult, capMem int, logFile *os.File) {
	if c.isStopping() {
		return
	}
	// If cancelled or preempted externally, or sent back to the queue
	// (its machine was stopped), do not overwrite state.
	cur, ok, _ := c.store.GetJob(j.ID)
	if !ok || cur.State != model.StateRunning || cur.Attempt() != j.Attempt() {
		return
	}

	// Check configured + default infrastructure crash patterns.
	infraReason := res.InfraError
	if infraReason == "" && res.ExitCode != 0 {
		if logBytes, err := os.ReadFile(j.LogPath); err == nil {
			logText := string(logBytes)
			patterns := append([]string(nil), defaultInfraPatterns...)
			patterns = append(patterns, j.InfraPatterns...)
			for _, pat := range patterns {
				if pat != "" && strings.Contains(logText, pat) {
					infraReason = "matched infra pattern: " + pat
					break
				}
			}
		}
	}

	if infraReason != "" {
		c.handleInfraFailure(cur, m, infraReason, res.PeakMemMB)
		return
	}
	if res.PrepareSec > 0 || res.CheckoutSec > 0 || res.RunSec > 0 || res.SidecarPeakMB > 0 {
		if latest, ok, _ := c.store.GetJob(j.ID); ok {
			latest.SidecarPeakMB = res.SidecarPeakMB
			latest.PrepareSec = res.PrepareSec
			latest.CheckoutSec = res.CheckoutSec
			latest.RunSec = res.RunSec
			_ = c.store.SaveJob(latest)
		}
	}
	if res.ExitCode == 0 {
		if len(j.Artifacts) > 0 {
			if collected, aerr := c.collectArtifacts(ctx, m, j); aerr != nil {
				_, _ = fmt.Fprintf(logFile, "\ntakt: warning collecting artifacts: %v\n", aerr)
			} else if len(collected) > 0 {
				_, _ = fmt.Fprintf(logFile, "\ntakt: collected %d artifact(s): %s\n", len(collected), strings.Join(collected, ", "))
			}
		}
		c.finishJob(j.ID, model.StateDone, 0, res.PeakMemMB, res.AvgCPUCores, res.PeakCPUCores, "", "", m)
		return
	}
	if strings.HasPrefix(res.FailReason, "killed: memory cap ") {
		c.handleMemoryCapOOM(cur, m, capMem, res.PeakMemMB, res.FailReason)
		return
	}
	failReason := res.FailReason
	if failReason == "" {
		failReason = fmt.Sprintf("exit %d", res.ExitCode)
	}
	c.finishJob(j.ID, model.StateFailed, res.ExitCode, res.PeakMemMB, res.AvgCPUCores, res.PeakCPUCores, failReason, "", m)
}

func (c *Coordinator) handleMemoryCapOOM(j model.Job, m model.Machine, capMemMB, peakMemMB int, reason string) {
	m = c.hostOf(m) // history, sizing and failures count against the physical machine
	now := time.Now()
	dur := now.Sub(j.StartedAt).Seconds()
	observed := peakMemMB
	if capMemMB > observed {
		observed = capMemMB
	}
	// Record the observed peak as an OOM so learned sizing immediately raises above it.
	_ = c.store.RecordHistoryFull(j.Project, j.Kind, m.Name, dur, observed, 0, 0, "oom", now)

	// Compute 1.5x cap (rounded up to 512 MB), bounded by what fits on the largest online machine.
	bumped := ((int(float64(observed)*1.5) + 511) / 512) * 512
	if bumped < observed+512 {
		bumped = observed + 512
	}
	machines, _ := c.store.ListMachines()
	maxFit := 0
	for _, cand := range machines {
		if !cand.Online || cand.EphemeralJob != "" {
			continue
		}
		avail := cand.MemTotalMB - sched.DefaultMemHeadroomMB
		if avail > maxFit {
			maxFit = avail
		}
	}
	if maxFit > 0 && bumped > maxFit {
		bumped = (maxFit / 512) * 512
	}

	if j.Retries == 0 && bumped > capMemMB {
		j.Retries++
		j.Needs.MemMB = bumped
		j.MemClampMB, j.ClampNote = 0, "" // judged again against the bigger ask
		j.State = model.StateQueued
		j.Machine, j.VM = "", ""
		j.PeakMemMB = observed
		j.WasteCause = "infra"
		j.Reason = fmt.Sprintf("retrying with %dM RAM after %s", bumped, reason)
		_ = c.store.SaveJob(j)
		c.triggerTick()
		return
	}
	c.finishJob(j.ID, model.StateLost, 137, observed, 0, 0, reason, "infra", m)
}

func (c *Coordinator) handleInfraFailure(j model.Job, m model.Machine, reason string, peakMemMB int) {
	m = c.hostOf(m) // history, sizing and failures count against the physical machine
	if cur, ok, _ := c.store.GetJob(j.ID); !ok || cur.State != model.StateRunning || cur.Attempt() != j.Attempt() {
		// Cancelled, or back in the queue because its machine was stopped:
		// this run ending is no failure, and uses up no retry.
		return
	}
	now := time.Now()
	dur := now.Sub(j.StartedAt).Seconds()
	_ = c.store.RecordHistory(j.Kind, m.Name, dur, peakMemMB, "infra", now)

	// Update machine consecutive infra failure counter & cooldown.
	if fresh, ok, _ := c.store.GetMachine(m.Name); ok {
		fresh.ConsecInfra++
		if fresh.ConsecInfra >= 2 {
			fresh.CooldownUntil = now.Add(CooldownPeriod)
		}
		_ = c.store.UpsertMachine(fresh)
	}

	if j.Retries < 1 {
		j.TriedMachines = append(j.TriedMachines, m.Name)
		// Only requeue for retry elsewhere if another online machine can statically fit this job.
		hasAlternative := false
		if machines, merr := c.store.ListMachines(); merr == nil {
			n := sched.EffectiveNeeds(j, nil)
			for _, cand := range machines {
				if sched.MachineFitsStatic(cand, j, n, now) {
					hasAlternative = true
					break
				}
			}
		}
		if hasAlternative {
			j.Retries++
			j.State = model.StateQueued
			j.Machine, j.VM = "", ""
			j.Reason = "retrying elsewhere after infra failure: " + reason
			_ = c.store.SaveJob(j)
			c.triggerTick()
			return
		}
	}
	c.finishJob(j.ID, model.StateLost, 1, peakMemMB, 0, 0, "infra failure: "+reason, "infra", m)
}

func (c *Coordinator) finishJob(jobID string, state model.JobState, exitCode, peakMemMB int, avgCores, peakCores float64, reason, wasteCause string, m model.Machine) {
	m = c.hostOf(m) // history, sizing and failures count against the physical machine
	if j, ok, _ := c.store.GetJob(jobID); ok {
		_ = os.Remove(attachOffsetPath(j.LogPath)) // the job is over; nothing attaches again
	}
	now := time.Now()
	c.mu.Lock()
	j, ok, _ := c.store.GetJob(jobID)
	if !ok || j.State != model.StateRunning {
		// Already over, or back in the queue (its machine was stopped):
		// the run that ended here no longer decides how the job ends.
		c.mu.Unlock()
		return
	}
	j.State = state
	j.ExitCode = exitCode
	j.PeakMemMB = peakMemMB
	j.AvgCPUCores = avgCores
	j.PeakCPUCores = peakCores
	j.Reason = reason
	j.WasteCause = wasteCause
	j.EndedAt = now

	dur := now.Sub(j.StartedAt).Seconds()
	if state == model.StateDone {
		_ = c.store.RecordHistoryRun(j.Project, j.Kind, m.Name, dur, peakMemMB, j.SidecarPeakMB, avgCores, peakCores, "done", now)
		if hist, err := c.store.LoadHistoryStats(); err == nil {
			j.SizingHint = sched.OverAskHint(j, hist)
		}
		if fresh, ok, _ := c.store.GetMachine(m.Name); ok {
			fresh.LastSuccessAt = now
			fresh.ConsecInfra = 0
			fresh.CooldownUntil = time.Time{}
			_ = c.store.UpsertMachine(fresh)
		}
	} else if state == model.StateFailed {
		_ = c.store.RecordHistoryRun(j.Project, j.Kind, m.Name, dur, peakMemMB, j.SidecarPeakMB, avgCores, peakCores, "failed", now)
		active, _ := c.store.ListJobsByStates(model.StateQueued, model.StateRunning)
		for _, act := range sched.GroupFailFast(j, active) {
			c.cancelLocked(act.JobID, act.Reason, "fail_fast")
		}
	}
	_ = c.store.SaveJob(j)

	// Propagate terminal state to any in-flight deduplicated jobs attached to this one.
	attachedIDs := c.attached[jobID]
	delete(c.attached, jobID)
	var attachedFinished []model.Job
	for _, aid := range attachedIDs {
		if aj, ok, _ := c.store.GetJob(aid); ok && !aj.State.Terminal() {
			aj.State = state
			aj.ExitCode = exitCode
			aj.PeakMemMB = peakMemMB
			aj.Machine, aj.VM = j.Machine, j.VM
			// It ran as the job it attached to: without that job's start,
			// its duration came out as the time since year 1.
			aj.StartedAt = j.StartedAt
			aj.EndedAt = now
			_ = c.store.SaveJob(aj)
			attachedFinished = append(attachedFinished, aj)
		}
	}
	c.mu.Unlock()

	c.notifyWaiters(j)
	for _, aj := range attachedFinished {
		c.notifyWaiters(aj)
	}
	c.triggerTick()
}

func (c *Coordinator) Cancel(jobID, reason string) error {
	c.mu.Lock()
	err := c.cancelLocked(jobID, reason, "cancelled")
	c.mu.Unlock()
	c.triggerTick()
	return err
}

func (c *Coordinator) cancelLocked(jobID, reason, wasteCause string) error {
	j, ok, err := c.store.GetJob(jobID)
	if err != nil || !ok {
		return fmt.Errorf("job %s not found", jobID)
	}
	if j.State.Terminal() {
		return nil
	}
	if cancel, ok := c.cancels[jobID]; ok {
		cancel()
		delete(c.cancels, jobID)
	}
	if j.Machine != "" {
		if m, mok, _ := c.store.GetMachine(j.Machine); mok {
			go c.stopOnWorker(m, jobID)
		}
	}
	j.State = model.StateCancelled
	j.Reason = reason
	j.WasteCause = wasteCause
	j.EndedAt = time.Now()
	_ = c.store.SaveJob(j)
	go c.notifyWaiters(j)
	return nil
}

// Wait blocks until jobID reaches a terminal state.
func (c *Coordinator) Wait(ctx context.Context, jobID string) (model.Job, error) {
	c.mu.Lock()
	j, ok, err := c.store.GetJob(jobID)
	if err != nil || !ok {
		c.mu.Unlock()
		return model.Job{}, fmt.Errorf("job %s not found", jobID)
	}
	if j.State.Terminal() {
		c.mu.Unlock()
		return j, nil
	}
	ch := make(chan model.Job, 1)
	c.waiters[jobID] = append(c.waiters[jobID], ch)
	c.mu.Unlock()

	select {
	case done := <-ch:
		return done, nil
	case <-ctx.Done():
		c.mu.Lock()
		ws := c.waiters[jobID]
		for i, w := range ws {
			if w == ch {
				ws = append(ws[:i:i], ws[i+1:]...)
				break
			}
		}
		if len(ws) == 0 {
			delete(c.waiters, jobID)
		} else {
			c.waiters[jobID] = ws
		}
		c.mu.Unlock()
		return model.Job{}, ctx.Err()
	}
}

func (c *Coordinator) notifyWaiters(j model.Job) {
	c.mu.Lock()
	c.notifyWaitersLocked(j)
	c.mu.Unlock()
}

func (c *Coordinator) notifyWaitersLocked(j model.Job) {
	chans := c.waiters[j.ID]
	delete(c.waiters, j.ID)
	if j.State.Terminal() {
		c.dropSealedLocked(j.ID)
	}
	for _, ch := range chans {
		select {
		case ch <- j:
		default:
		}
	}
}

// AddMachine registers a new machine (already probed) in the store.
func (c *Coordinator) AddMachine(m model.Machine) error {
	if err := c.store.UpsertMachine(m); err != nil {
		return err
	}
	c.triggerTick()
	return nil
}

// Status builds a full coordinator status summary.
func (c *Coordinator) Status() (model.StatusSummary, error) {
	machines, err := c.store.ListMachines()
	if err != nil {
		return model.StatusSummary{}, err
	}
	running, _ := c.store.ListJobsByStates(model.StateRunning)
	queued, _ := c.store.ListJobsByStates(model.StateQueued)
	recent, _ := c.store.ListRecentJobs(50)
	history, _ := c.store.LoadHistoryStats()
	p50, p90, waste, dedupeHits, _ := c.store.ComputeMetrics(time.Now().Add(-24 * time.Hour))

	c.mu.Lock()
	draining := c.draining
	held := make(map[string]string, len(c.held))
	for k, v := range c.held {
		held[k] = v
	}
	telLatest := make(map[string]*model.MachineTelemetry, len(c.telemetryLatest))
	for k, v := range c.telemetryLatest {
		cp := *v
		telLatest[k] = &cp
	}
	telHist := make(map[string][]model.TelemetryPoint, len(c.telemetryHist))
	for k, v := range c.telemetryHist {
		cp := make([]model.TelemetryPoint, len(v))
		copy(cp, v)
		telHist[k] = cp
	}
	c.mu.Unlock()

	now := time.Now()
	usageByMachine := make(map[string]sched.MachineUsage, len(machines))
	ms := make([]model.MachineStatus, 0, len(machines))
	for _, m := range machines {
		if m.EphemeralJob != "" {
			continue // a Windows job's own VM: its host shows the job
		}
		if t, ok := telLatest[m.Name]; ok {
			m.Telemetry = t
		}
		if h, ok := telHist[m.Name]; ok {
			m.History = h
		}
		item := model.MachineStatus{Machine: m}
		item.State = m.MachineState()
		item.Runs = m.Capabilities()
		item.InteractiveOn, item.InteractiveCores, item.InteractiveMemMB = m.InteractiveMode(), sched.InteractiveCores(m), sched.InteractiveMem(m)
		if m.Name != "local" && m.SSHHost != "local" {
			item.SleepWhyNot = m.Power.WhyNot()
		}
		var u sched.MachineUsage
		for _, r := range running {
			if r.Machine == m.Name {
				n := sched.EffectiveNeeds(r, history)
				item.RunningJobs++
				item.ReservedCores += n.Cores
				item.ReservedMemMB += n.MemMB
				u.Jobs++
				u.Cores += n.Cores
				u.MemMB += n.MemMB
				if sched.InDockerVM(m, r) {
					u.VMMemMB += n.MemMB
				}
				if m.OS == "darwin" && r.Container == nil {
					u.MacJobs++
				}
				if sched.InWindowsVM(m, r) {
					u.WinJobs++
				}
				u.GPUMemMB += n.GPUMemMB
				if n.Exclusive {
					u.Exclusive = true
				}
			}
		}
		usageByMachine[m.Name] = u
		ms = append(ms, item)
	}
	order := c.machineOrder(machines)
	model.SortMachines(ms, func(m model.MachineStatus) model.Machine { return m.Machine }, order)
	for i := range queued {
		w := waitWordsFor(queued[i], ms, usageByMachine, held[queued[i].ID], history, draining, now)
		queued[i].WaitReason, queued[i].WaitRoom, queued[i].WaitShort = w.why, w.room, w.short
	}
	for i, r := range running {
		if r.VM == "" {
			// Started before jobs recorded their VM: its machine says.
			for _, m := range machines {
				if m.Name == r.Machine {
					running[i].VM = sched.VMKind(m, r)
				}
			}
		}
	}
	events, _ := c.store.ListEvents(50)
	if events == nil {
		events = []model.Event{}
	}
	return model.StatusSummary{
		CoordinatorVersion: model.BuildVersion,
		Machines:           ms,
		Order:              order,
		Running:            running,
		Queued:             queued,
		Recent:             recent,
		MedianSubmitSec:    p50,
		P90SubmitSec:       p90,
		WasteHours:         waste,
		DedupeHits:         dedupeHits,
		Events:             events,
	}, nil
}

// ServeUnix starts the coordinator HTTP/JSON API on a Unix domain socket.
func (c *Coordinator) ServeUnix(ctx context.Context) error {
	sock := SocketPath(c.stateDir)
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	_ = os.Chmod(sock, 0o600)

	c.StartLoops()
	srv := &http.Server{Handler: c.routes()}
	go func() {
		<-ctx.Done()
		c.mu.Lock()
		c.stopping = true
		c.mu.Unlock()
		_ = srv.Close()
		_ = os.Remove(sock)
	}()
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// routes is the client API on the coordinator's own Unix socket: all of it.
func (c *Coordinator) routes() http.Handler {
	mux := http.NewServeMux()
	c.addRoutes(mux, false)
	return mux
}

// addRoutes registers the client API. Over the network (remote) the
// fleet-administration routes (join-command, remove, add, drain) refuse:
// they stay with whoever sits at the coordinator. A machine's own settings
// (pause, auto-sleep) are its own to change from there too.
func (c *Coordinator) addRoutes(mux *http.ServeMux, remote bool) {
	c.addWindowsRoutes(mux)
	withVersion := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Takt-Version", model.BuildVersion)
			h(w, r)
		}
	}
	admin := func(h http.HandlerFunc) http.HandlerFunc {
		if !remote {
			return h
		}
		return func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "this runs on the coordinator's machine only", http.StatusForbidden)
		}
	}
	mux.HandleFunc("GET /status", withVersion(func(w http.ResponseWriter, r *http.Request) {
		st, err := c.Status()
		writeJSON(w, st, err)
	}))
	mux.HandleFunc("GET /machines", withVersion(func(w http.ResponseWriter, r *http.Request) {
		ms, err := c.store.ListMachines()
		for i := range ms {
			ms[i].State = ms[i].MachineState()
		}
		model.SortMachines(ms, func(m model.Machine) model.Machine { return m }, c.machineOrder(ms))
		writeJSON(w, ms, err)
	}))
	mux.HandleFunc("GET /capabilities", withVersion(func(w http.ResponseWriter, r *http.Request) {
		caps, err := c.Capabilities()
		writeJSON(w, caps, err)
	}))
	// Stop using, use again, auto-sleep, what it runs and check again: from the
	// coordinator's machine for any machine; from another joined machine
	// only for itself (a person at a laptop stops using that laptop).
	onlyItself := func(w http.ResponseWriter, r *http.Request, name string) bool {
		from := clientMachine(r)
		if from == "" {
			return true
		}
		if target, err := c.resolveMachine(name); err == nil && target.Name != from {
			http.Error(w, fmt.Sprintf("%s can change only its own settings; change %s from the coordinator's machine or from %s", from, target.Name, target.Name), http.StatusForbidden)
			return false
		}
		return true
	}
	pause := func(on bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Machine string `json:"machine"`
			}
			if r.ContentLength != 0 {
				if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
			}
			from := clientMachine(r)
			name := in.Machine
			if name == "" {
				name = from
			}
			if name == "" {
				http.Error(w, "name the machine (takt stop-using <machine>)", 400)
				return
			}
			if !onlyItself(w, r, name) {
				return
			}
			res, err := c.StopUsing(name, on)
			writeJSON(w, res, err)
		}
	}
	mux.HandleFunc("POST /pause", withVersion(pause(true)))
	mux.HandleFunc("POST /resume", withVersion(pause(false)))
	mux.HandleFunc("POST /machines/{name}/check", withVersion(func(w http.ResponseWriter, r *http.Request) {
		if !onlyItself(w, r, r.PathValue("name")) {
			return
		}
		ms, err := c.CheckAgain(r.PathValue("name"))
		writeJSON(w, ms, err)
	}))
	mux.HandleFunc("POST /machines", withVersion(admin(func(w http.ResponseWriter, r *http.Request) {
		var m model.Machine
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, m, c.AddMachine(m))
	})))
	mux.HandleFunc("POST /join-command", withVersion(admin(func(w http.ResponseWriter, r *http.Request) {
		lines, err := c.JoinCommand()
		writeJSON(w, map[string]any{"line": lines.Sh, "windows_line": lines.PowerShell, "hosts": linkHosts()}, err)
	})))
	mux.HandleFunc("POST /machines/{name}/sleep", withVersion(func(w http.ResponseWriter, r *http.Request) {
		err := c.Sleep(r.PathValue("name"))
		writeJSON(w, map[string]string{"asleep": r.PathValue("name")}, err)
	}))
	mux.HandleFunc("POST /machines/{name}/wake", withVersion(func(w http.ResponseWriter, r *http.Request) {
		took, err := c.Wake(r.Context(), r.PathValue("name"))
		writeJSON(w, map[string]any{"awake": r.PathValue("name"), "took_sec": took.Seconds()}, err)
	}))
	mux.HandleFunc("POST /machines/{name}/settings", withVersion(func(w http.ResponseWriter, r *http.Request) {
		if !onlyItself(w, r, r.PathValue("name")) {
			return
		}
		var in struct {
			AutoSleep   *bool `json:"auto_sleep"`
			Interactive *bool `json:"interactive"`
			Desktop     *bool `json:"desktop"` // its name before Interactive, from an older CLI
			WindowsVMs  *bool `json:"windows_vms"`
			MacOSVMs    *bool `json:"macos_vms"`
			LinuxVM     *bool `json:"linux_vm"`
			// MCP names the agent session that asks, for the log line.
			MCP string `json:"mcp"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if in.Interactive == nil {
			in.Interactive = in.Desktop
		}
		from := "the CLI or MCP"
		if in.MCP != "" {
			from = "MCP (" + sessionLabel(in.MCP) + ")"
		}
		var err error
		if in.AutoSleep != nil {
			err = c.SetAutoSleepFrom(r.PathValue("name"), *in.AutoSleep, from)
		}
		if in.Interactive != nil && err == nil {
			err = c.SetInteractiveFrom(r.PathValue("name"), *in.Interactive, from)
		}
		for key, on := range map[string]*bool{"windows_vms": in.WindowsVMs, "macos_vms": in.MacOSVMs, "linux_vm": in.LinuxVM} {
			if on != nil && err == nil {
				err = c.SetCapabilityFrom(r.PathValue("name"), key, *on, from)
			}
		}
		writeJSON(w, map[string]string{"machine": r.PathValue("name")}, err)
	}))
	mux.HandleFunc("DELETE /machines/{name}", withVersion(admin(func(w http.ResponseWriter, r *http.Request) {
		err := c.RemoveMachine(r.PathValue("name"))
		writeJSON(w, map[string]string{"removed": r.PathValue("name")}, err)
	})))
	mux.HandleFunc("POST /submit", withVersion(func(w http.ResponseWriter, r *http.Request) {
		var req SubmitRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		j := req.Job
		j.SealedSecrets = req.SealedSecrets
		// Who submitted is the token's machine, never what the request says;
		// its process id means nothing on this machine.
		j.Submitter = clientMachine(r)
		if j.Submitter != "" {
			j.SubmitterPID = 0
		}
		out, err := c.Submit(j)
		writeJSON(w, out, err)
	}))
	mux.HandleFunc("POST /drain", withVersion(admin(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.draining = true
		c.mu.Unlock()
		// Wait until all running jobs finish (or client disconnects).
		for {
			running, _ := c.store.ListJobsByStates(model.StateRunning)
			if len(running) == 0 {
				writeJSON(w, map[string]string{"status": "drained"}, nil)
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(1 * time.Second):
			}
		}
	})))
	mux.HandleFunc("GET /jobs/{id}", withVersion(func(w http.ResponseWriter, r *http.Request) {
		j, ok, err := c.store.GetJob(r.PathValue("id"))
		if !ok && err == nil {
			http.Error(w, "not found", 404)
			return
		}
		writeJSON(w, j, err)
	}))
	mux.HandleFunc("GET /jobs/{id}/wait", withVersion(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		j, err := c.Wait(r.Context(), id)
		if err != nil && r.Context().Err() != nil {
			// Never cancel queued jobs when the coordinator itself is draining/restarting,
			// or when the local submitter process is still alive (it will reconnect).
			c.mu.Lock()
			restarting := c.draining || c.stopping
			c.mu.Unlock()
			if restarting {
				return
			}
			if cur, ok, _ := c.store.GetJob(id); ok && cur.State == model.StateQueued && !cur.Detached {
				if cur.SubmitterPID > 0 && processAlive(cur.SubmitterPID) {
					return
				}
				if cur.Submitter != "" {
					// Another machine's wait crosses the network and may
					// drop and come back; the tick cancels the job once no
					// one has waited on it for a while.
					return
				}
				_ = c.Cancel(id, "submitter disconnected while queued")
			}
			return
		}
		writeJSON(w, j, err)
	}))
	mux.HandleFunc("GET /jobs/{id}/logs", withVersion(func(w http.ResponseWriter, r *http.Request) {
		j, ok, err := c.store.GetJob(r.PathValue("id"))
		if err != nil || !ok {
			http.Error(w, "not found", 404)
			return
		}
		f, err := os.Open(j.LogPath)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = io.Copy(w, f)
	}))
	mux.HandleFunc("POST /jobs/{id}/cancel", withVersion(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "cancelled"}, c.Cancel(r.PathValue("id"), "cancelled by user"))
	}))
	mux.HandleFunc("POST /groups/{id}/cancel", withVersion(func(w http.ResponseWriter, r *http.Request) {
		jobs, _ := c.store.ListGroupJobs(r.PathValue("id"))
		for _, j := range jobs {
			_ = c.Cancel(j.ID, "group cancelled")
		}
		writeJSON(w, map[string]int{"cancelled": len(jobs)}, nil)
	}))
	mux.HandleFunc("GET /repos/{id}/haves", withVersion(c.repoHaves))
	mux.HandleFunc("POST /repos/{id}/bundle", withVersion(c.repoBundle))
	mux.HandleFunc("POST /repos/{id}/refs", withVersion(c.repoSetRef))
}

func writeJSON(w http.ResponseWriter, v any, err error) {
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newJobID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

// explainWaitReason says why a queued job hasn't started, in words.
func explainWaitReason(
	j model.Job,
	machines []model.MachineStatus,
	usageByMachine map[string]sched.MachineUsage,
	waking string,
	history map[string]model.HistoryStats,
	draining bool,
	now time.Time,
) string {
	why, _ := waitReason(j, machines, usageByMachine, waking, history, draining, now)
	return why
}

// waitReason is explainWaitReason plus room: when the job waits only for
// room on machines any job could use, what those machines are short of,
// without the job's own needs ("workstation: 0 of 24 cores free · gpubox: ..."). Jobs
// waiting for the same room say so once on the dashboard.
func waitReason(
	j model.Job,
	machines []model.MachineStatus,
	usageByMachine map[string]sched.MachineUsage,
	waking string,
	history map[string]model.HistoryStats,
	draining bool,
	now time.Time,
) (why, room string) {
	w := waitWordsFor(j, machines, usageByMachine, waking, history, draining, now)
	return w.why, w.room
}

// waitWords is why a queued job waits: in full (why), the room the
// machines it could use lack (room, see waitReason), and in a few words for
// the dashboard's queue line (short: "workstation full · server full",
// "needs cuda", "waits for mac-builder").
type waitWords struct {
	why, room, short string
}

func waitWordsFor(
	j model.Job,
	machines []model.MachineStatus,
	usageByMachine map[string]sched.MachineUsage,
	waking string,
	history map[string]model.HistoryStats,
	draining bool,
	now time.Time,
) waitWords {
	if draining {
		return waitWords{why: "coordinator draining for restart", short: "draining for a restart"}
	}
	if waking != "" {
		short, _, _ := strings.Cut(waking, " (")
		return waitWords{why: waking, short: short}
	}
	n := sched.EffectiveNeeds(j, history)
	plain := make([]model.Machine, 0, len(machines))
	for _, m := range machines {
		plain = append(plain, m.Machine)
	}
	n, clampNote := sched.ClampNeeds(plain, func(name string) sched.MachineUsage { return usageByMachine[name] }, j, n, now)
	w := explainRefusals(j, n, machines, usageByMachine, now)
	if clampNote != "" {
		w.why, w.room = clampNote+"; "+w.why, ""
	}
	return w
}

// shortState is a machine's refusal in a word or two: "full", "asleep",
// "stopped".
func shortState(r sched.Refusal) string {
	s := r.State
	switch {
	case strings.HasPrefix(s, "asleep"):
		return "asleep"
	case strings.HasPrefix(s, "stopped"):
		return "stopped"
	case s == "offline":
		return "offline"
	case strings.HasPrefix(s, "resting"):
		return "resting"
	case strings.HasPrefix(s, "has room"):
		return "starting"
	case strings.HasPrefix(s, "already tried"):
		return "failed there once"
	case r.Busy:
		return "full"
	case r.Need != "":
		return "too small"
	}
	return "can't run it"
}

// neededShort is "needs cuda · " for a job that asked for features, or "".
func neededShort(features []string) string {
	if asked := askedFeatures(features); len(asked) > 0 {
		return "needs " + strings.Join(asked, ", ") + " · "
	}
	return ""
}

func explainRefusals(j model.Job, n model.Needs, machines []model.MachineStatus, usageByMachine map[string]sched.MachineUsage, now time.Time) waitWords {
	why, room := explainRefusalsWhy(j, n, machines, usageByMachine, now)
	return waitWords{why: why, room: room, short: shortRefusals(j, n, machines, usageByMachine, now)}
}

// shortRefusals is explainRefusals' reason in a few words.
func shortRefusals(j model.Job, n model.Needs, machines []model.MachineStatus, usageByMachine map[string]sched.MachineUsage, now time.Time) string {
	var could, paused []model.MachineStatus
	for _, m := range machines {
		if !m.Online && !m.Paused() {
			continue
		}
		if !featuresMatch(m.Machine, n.Features) {
			continue
		}
		if m.Paused() {
			paused = append(paused, m)
		} else {
			could = append(could, m)
		}
	}
	if len(could) == 0 && len(paused) > 0 {
		names := make([]string, len(paused))
		for i, m := range paused {
			names[i] = machineLabelFor(m.Machine)
		}
		return neededShort(n.Features) + joinOr(names) + " stopped"
	}
	could = append(could, paused...)
	if len(could) == 0 {
		for _, f := range n.Features {
			if f != "local" && !strings.HasPrefix(f, "on:") {
				continue
			}
			for _, m := range machines {
				if m.HasFeature(f) {
					return neededShort(n.Features) + "waits for " + machineLabelFor(m.Machine)
				}
			}
		}
		if asked := askedFeatures(n.Features); len(asked) > 0 {
			return "needs " + strings.Join(asked, ", ")
		}
		return "no machine online"
	}
	if len(could) == 1 {
		return neededShort(n.Features) + "waits for " + machineLabelFor(could[0].Machine)
	}
	// Busy machines first: they are the ones that take it soonest.
	var busy, rest []string
	for _, m := range could {
		r := sched.Refuse(m.Machine, usageByMachine[m.Name], j, n, now)
		if r.State == "" {
			r = sched.Refusal{State: "has room; starts in a moment", Busy: true}
		}
		part := machineLabelFor(m.Machine) + " " + shortState(r)
		if r.Busy {
			busy = append(busy, part)
		} else {
			rest = append(rest, part)
		}
	}
	parts := append(busy, rest...)
	if len(parts) > 3 {
		parts = append(parts[:3:3], fmt.Sprintf("%d more", len(parts)-3))
	}
	return neededShort(n.Features) + strings.Join(parts, " · ")
}

// featuresMatch says whether m has every feature asked for and denies none.
func featuresMatch(m model.Machine, features []string) bool {
	for _, req := range features {
		if req == sched.WindowsNative {
			if !sched.NativeWindows(m) {
				return false
			}
			continue
		}
		if !m.HasFeature(req) {
			return false
		}
		for _, denied := range m.Constraints.DenyFeatures {
			if denied == req {
				return false
			}
		}
	}
	return true
}

func explainRefusalsWhy(j model.Job, n model.Needs, machines []model.MachineStatus, usageByMachine map[string]sched.MachineUsage, now time.Time) (why, room string) {
	// When no machine runs it now: a machine building its Windows image
	// says so first, then a machine that runs it once one of its settings
	// is on names the command.
	plainAll := make([]model.Machine, len(machines))
	for i, m := range machines {
		plainAll[i] = m.Machine
	}
	if why, ok := sched.WindowsVMWait(plainAll, n.Features); ok && why != sched.WindowsVMsOff {
		return why, ""
	}
	if why, ok := settingWait(plainAll, j, n); ok {
		return why, ""
	}
	var featMatch, paused []model.MachineStatus
	for _, m := range machines {
		if !m.Online && !m.Paused() {
			continue
		}
		ok := featuresMatch(m.Machine, n.Features)
		switch {
		case ok && m.Paused():
			paused = append(paused, m)
		case ok:
			featMatch = append(featMatch, m)
		}
	}
	// Stopped machines come last: what keeps the others busy says more.
	if len(featMatch) == 0 && len(paused) > 0 {
		names := make([]string, len(paused))
		for i, m := range paused {
			names[i] = machineLabelFor(m.Machine)
		}
		return "waits for " + joinOr(names) + " to be used again", ""
	}
	featMatch = append(featMatch, paused...)
	if len(featMatch) == 0 {
		// Pinned to a machine that is away: say what it is doing.
		for _, f := range n.Features {
			if f != "local" && !strings.HasPrefix(f, "on:") {
				continue
			}
			for _, m := range machines {
				if m.HasFeature(f) {
					why = "waits for " + machineLabelFor(m.Machine) + ": " + sched.ExplainRefusal(m.Machine, usageByMachine[m.Name], j, n, now)
					if asked := askedFeatures(n.Features); len(asked) > 0 {
						why = "needs " + strings.Join(asked, ", ") + "; " + why
					}
					return why, ""
				}
			}
		}
		all := make([]model.Machine, len(machines))
		for i, m := range machines {
			all[i] = m.Machine
		}
		if why, ok := sched.GPUCapWait(all, n.Features); ok {
			return why, ""
		}
		if why, ok := sched.WindowsWait(all, j, n.Features); ok {
			return why, ""
		}
		if len(n.Features) > 0 {
			return describeNeeds(n.Features, j.Here) + " (no online machine)", ""
		}
		return "no online machine", ""
	}
	refusals := make([]sched.Refusal, len(featMatch))
	for i, m := range featMatch {
		refusals[i] = sched.Refuse(m.Machine, usageByMachine[m.Name], j, n, now)
		if refusals[i].State == "" {
			refusals[i] = sched.Refusal{State: "has room; starts in a moment", Busy: true}
		}
	}
	// One machine can run it (--here, the operator's pin, or the only one
	// with a feature): name it once.
	if len(featMatch) == 1 {
		r := refusals[0]
		state := r.State
		if strings.HasPrefix(state, "Linux VM ") || strings.HasPrefix(state, "Docker ") {
			state = "its " + state
		}
		why = "waits for " + machineLabelFor(featMatch[0].Machine) + ": " + sched.Refusal{State: state, Need: r.Need}.String()
		if asked := askedFeatures(n.Features); len(asked) > 0 {
			why = "needs " + strings.Join(asked, ", ") + "; " + why
		}
		return why, ""
	}
	// Several could: each one's state, the ones only short of room first,
	// and what the job needs the first time it differs. The ones that can't
	// take it as things are come last, in short ("laptop: stopped since
	// 18:01", without what to do about it).
	var parts, roomParts []string
	saidNeed := map[string]bool{}
	for _, wantBusy := range []bool{true, false} {
		for i, m := range featMatch {
			r := refusals[i]
			if r.Busy != wantBusy {
				continue
			}
			label := machineLabelFor(m.Machine)
			state, _, _ := strings.Cut(r.State, "; ")
			part := label + ": " + state
			if r.Need != "" && !saidNeed[r.Need] {
				part += " (needs " + r.Need + ")"
				saidNeed[r.Need] = true
			}
			parts = append(parts, part)
			if r.Busy {
				roomParts = append(roomParts, label+": "+state)
			}
		}
	}
	if len(askedFeatures(n.Features)) == 0 && len(roomParts) > 0 {
		room = strings.Join(roomParts, " · ")
	}
	return strings.Join(parts, " · "), room
}

// askedFeatures are the features a job asked for itself, without --here and
// the operator's pin, which the wait reason says by naming the machine.
func askedFeatures(features []string) []string {
	var out []string
	for _, f := range features {
		if f != "local" && !strings.HasPrefix(f, "on:") {
			out = append(out, f)
		}
	}
	return out
}

// joinOr lists names for people: "a", "a or b", "a, b or c".
func joinOr(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

func normalizeKind(cmd string) string {
	s := strings.TrimSpace(cmd)
	// Unwrap outer bash/sh -lc "..." or -c '...' wrapper if present.
	for _, pfx := range []string{"bash -lc ", "bash -c ", "sh -lc ", "sh -c ", "zsh -lc ", "zsh -c "} {
		if strings.HasPrefix(s, pfx) {
			s = strings.TrimSpace(s[len(pfx):])
			if len(s) >= 2 && ((s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"')) {
				s = s[1 : len(s)-1]
			}
			break
		}
	}
	// Split into shell statements on &&, ;, || while respecting quotes and $(...).
	segments := splitShellStatements(s)
	setupCmds := map[string]bool{
		"cd": true, "export": true, "set": true, "ulimit": true, "source": true, ".": true,
		"mkdir": true, "rm": true, "chmod": true, "eval": true, "unset": true, "true": true,
	}
	var chosen []string
	for _, seg := range segments {
		toks := splitShellTokens(seg)
		// Drop leading env assignments (KEY=VAL) and wrapper commands.
		i := 0
		for i < len(toks) {
			t := toks[i]
			if strings.Contains(t, "=") && !strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "/") {
				i++
				continue
			}
			if t == "env" || t == "nohup" || t == "nice" {
				i++
				continue
			}
			if t == "timeout" && i+1 < len(toks) {
				i += 2
				continue
			}
			if t == "mise" && i+1 < len(toks) && (toks[i+1] == "x" || toks[i+1] == "exec") {
				// Skip until "--"
				j := i + 2
				for j < len(toks) && toks[j] != "--" {
					j++
				}
				if j < len(toks) {
					i = j + 1
					continue
				}
			}
			break
		}
		if i >= len(toks) {
			continue
		}
		head := toks[i]
		if setupCmds[head] {
			continue
		}
		if head == "bash" || head == "sh" || head == "zsh" {
			i++
			for i < len(toks) && strings.HasPrefix(toks[i], "-") {
				i++
			}
			if i >= len(toks) {
				continue
			}
		}
		chosen = toks[i:]
		break
	}
	if len(chosen) == 0 {
		return "job"
	}
	first := cleanTokenName(chosen[0])
	if first == "" {
		return "job"
	}
	// Keep subcommand for common runners (e.g. bin/rails test, go test, bundle exec rspec, script/takt-ci rest).
	if first == "bundle" && len(chosen) >= 3 && chosen[1] == "exec" {
		sub := cleanTokenName(chosen[2])
		if sub != "" {
			return sub
		}
	}
	runnerWithSub := map[string]bool{
		"bin/rails": true, "rails": true, "go": true, "npm": true, "yarn": true, "pnpm": true,
		"cargo": true, "pytest": true, "ruby": true, "python": true, "python3": true, "node": true,
		"script/takt-ci": true, "rake": true, "bin/rake": true, "bin/takt": true,
	}
	if runnerWithSub[first] && len(chosen) >= 2 {
		sub := cleanTokenName(chosen[1])
		if sub != "" && !strings.HasPrefix(sub, "-") {
			return first + " " + sub
		}
	}
	return first
}

func cleanTokenName(tok string) string {
	tok = strings.Trim(tok, "'\"")
	if tok == "" || strings.ContainsAny(tok, "$(){}|><;&`") {
		return ""
	}
	tok = strings.TrimPrefix(tok, "./")
	if strings.HasPrefix(tok, "bin/") || strings.HasPrefix(tok, "script/") {
		return tok
	}
	if strings.Contains(tok, "/") {
		return filepath.Base(tok)
	}
	return tok
}

func splitShellStatements(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	parenDepth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '(' {
			parenDepth++
			cur.WriteByte(ch)
			continue
		}
		if ch == ')' && parenDepth > 0 {
			parenDepth--
			cur.WriteByte(ch)
			continue
		}
		if parenDepth == 0 {
			if ch == ';' {
				if part := strings.TrimSpace(cur.String()); part != "" {
					out = append(out, part)
				}
				cur.Reset()
				continue
			}
			if (ch == '&' || ch == '|') && i+1 < len(s) && s[i+1] == ch {
				if part := strings.TrimSpace(cur.String()); part != "" {
					out = append(out, part)
				}
				cur.Reset()
				i++
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if part := strings.TrimSpace(cur.String()); part != "" {
		out = append(out, part)
	}
	return out
}

func splitShellTokens(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	parenDepth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '(' {
			parenDepth++
			cur.WriteByte(ch)
			continue
		}
		if ch == ')' && parenDepth > 0 {
			parenDepth--
			cur.WriteByte(ch)
			continue
		}
		if parenDepth == 0 && (ch == ' ' || ch == '\t' || ch == '\n') {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
