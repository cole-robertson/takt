package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"takt.now/takt/internal/power"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/registry"
	"takt.now/takt/internal/secrets"
)

// ExecRequest is passed to `takt worker exec` as JSON on stdin or in-process.
type ExecRequest struct {
	JobID         string   `json:"job_id"`
	Attempt       int      `json:"attempt,omitempty"`
	Features      []string `json:"features,omitempty"`       // what the job asked for (picks a macOS VM image)
	CanaryVersion string   `json:"canary_version,omitempty"` // run with this staged build (deploy canary)
	// Owner names the coordinator that started the attempt (its
	// CoordinatorID). It is kept in req.json, so a coordinator's reaper
	// leaves alone the jobs another coordinator on the machine started.
	Owner        string         `json:"owner,omitempty"`
	Command      string         `json:"command"`
	WorkDir      string         `json:"work_dir,omitempty"`
	WorkSubdir   string         `json:"work_subdir,omitempty"`
	Cores        int            `json:"cores"`
	MemMB        int            `json:"mem_mb"`
	SidecarMemMB int            `json:"sidecar_mem_mb,omitempty"` // cap for each compose sidecar that sets no limit
	Priority     model.Priority `json:"priority"`
	// Interactive: someone uses this machine (its Interactive mode), so the job runs
	// at the lowest CPU and IO priority and never slows them down.
	Interactive   bool     `json:"interactive,omitempty"`
	TimeoutSec    int      `json:"timeout_sec,omitempty"`
	Env           []string `json:"env,omitempty"`
	SealedSecrets string   `json:"sealed_secrets,omitempty"` // NaCl sealed box to this worker's PubKey
	RepoID        string   `json:"repo_id,omitempty"`
	SnapshotRef   string   `json:"snapshot_ref,omitempty"`
	BaseRef       string   `json:"base_ref,omitempty"`
	BaseBranch    string   `json:"base_branch,omitempty"`
	RemoteGitURL  string   `json:"remote_git_url,omitempty"`
	PrepareCmd    string   `json:"prepare_cmd,omitempty"` // runs before the job, in its container or VM
	// What the project's Windows jobs need (takt.yml windows), for a
	// Windows VM: it boots from the project's own image (winproject.go).
	WindowsSetup string           `json:"windows_setup,omitempty"`
	WindowsEnv   []string         `json:"windows_env,omitempty"`
	Project      string           `json:"project,omitempty"`
	Artifacts    []string         `json:"artifacts,omitempty"` // globs a Windows VM job copies back before its VM goes
	Container    *model.Container `json:"container,omitempty"`
	// Registry is how a job that can't use this machine's link config
	// reaches the coordinator's registry: one on the coordinator's own
	// machine, or in the Mac's Linux VM. Empty means the worker's link.
	Registry *registry.Access `json:"registry,omitempty"`

	// objectsDir is the mirror's objects a container checkout borrows (never serialized).
	objectsDir string
}

// ExecResult is the final status of a worker execution.
type ExecResult struct {
	ExitCode      int     `json:"exit_code"`
	PeakMemMB     int     `json:"peak_mem_mb"`
	SidecarPeakMB int     `json:"sidecar_peak_mb,omitempty"`
	AvgCPUCores   float64 `json:"avg_cpu_cores,omitempty"`
	PeakCPUCores  float64 `json:"peak_cpu_cores,omitempty"`
	PrepareSec    float64 `json:"prepare_sec,omitempty"`
	CheckoutSec   float64 `json:"checkout_sec,omitempty"` // checking the snapshot out, where that is its own step (a Windows job)
	RunSec        float64 `json:"run_sec,omitempty"`
	InfraError    string  `json:"infra_error,omitempty"`
	FailReason    string  `json:"fail_reason,omitempty"`
}

// Probe collects live machine specs, free memory, PSI, GPUs, and features.
func Probe(name, sshHost string) model.Machine { return ProbeWith(name, sshHost, false) }

// ProbeWith is Probe; freshPower detects the power settings again now
// instead of reusing a reading up to PowerProbeTTL old ("check again").
func ProbeWith(name, sshHost string, freshPower bool) model.Machine {
	hostShort := ""
	if h, err := os.Hostname(); err == nil {
		hostShort = strings.Split(h, ".")[0]
	}
	if name == "" {
		name = hostShort
	}
	m := model.Machine{
		Name:        name,
		Hostname:    hostShort,
		SSHHost:     sshHost,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Cores:       runtime.NumCPU(),
		Online:      true,
		LastProbeAt: time.Now(),
		Version:     model.BuildVersion,
	}
	if runtime.GOOS == "darwin" {
		m.FileVault = exec.Command("fdesetup", "isactive").Run() == nil
	}
	prof := newProbeProfiler()
	if runtime.GOOS == "darwin" {
		prefetchLive([][]string{append([]string{"ps"}, psSnapshotArgs...), {"vm_stat"}, {"memory_pressure"}, {"netstat", "-ibn"},
			append([]string{"ioreg"}, ioregDiskArgs...), append([]string{"ioreg"}, ioregGPUArgs...)})
	} else if runtime.GOOS == "linux" {
		prefetchLive([][]string{append([]string{"ps"}, psSnapshotArgs...)})
	}
	prof.step("cpu_load", func() { m.CPUUsePct, m.Load1 = probeCPUAndLoad() })
	prof.step("memory", func() { m.MemTotalMB, m.MemAvailMB, m.MemPSI = probeMemory() })
	prof.step("disk", func() { m.FreeDiskGB = probeFreeDiskGB() })
	var gpus []hostGPU
	prof.step("gpus", func() { gpus = probeHostGPUs(); m.GPUs = publicGPUs(gpus) })
	prof.step("telemetry", func() { m.Telemetry = probeTelemetry(m.MemTotalMB, m.MemAvailMB, m.GPUs) })
	if m.Telemetry != nil {
		if m.Telemetry.CPUUserPct+m.Telemetry.CPUSysPct > 0 {
			m.CPUUsePct = m.Telemetry.CPUUserPct + m.Telemetry.CPUSysPct
		}
		if m.Telemetry.Load1 > 0 {
			m.Load1 = m.Telemetry.Load1
		}
	}
	prof.step("static", func() {
		sp := loadStaticProbe()
		m.Features = append([]string(nil), sp.Features...)
		m.Docker = sp.Docker
	})
	prof.step("power", func() { m.Power = loadPower(freshPower) })
	m.Laptop = isLaptop()
	prof.step("windows_vm_host", func() { m.WindowsVMHost = probeWindowsVMHost(freshPower) })
	prof.step("linux_vm_host", func() { m.LinuxVMHost = probeLinuxVMHost(freshPower) })
	prof.step("readiness", func() { m.Readiness = readiness(m) })
	// Offer each GPU capability only where jobs can use it: CUDA on Linux
	// only through Docker's NVIDIA runtime (a card can move to a machine
	// without one), Metal only inside the Mac's macOS VMs.
	if len(gpus) > 0 {
		if runtime.GOOS == "darwin" {
			if m.HasFeature("macos-vm") {
				gpus[0].Caps = []string{"metal"}
			}
		} else {
			realGPUHost().assignCaps(gpus, runtime.GOOS != "linux" || (m.Docker != nil && m.Docker.GPU))
		}
		m.GPUs = publicGPUs(gpus)
		m.Features = append(m.Features, gpuFeatures(m.GPUs)...)
	}
	if sshHost == "local" {
		m.Features = append(m.Features, "local")
	}
	if pub, err := secrets.EnsureWorkerKey(""); err == nil {
		m.PubKey = pub
	}
	prof.done()
	return m
}

// probeProfiler prints per-step probe durations to stderr when
// TAKT_PROBE_PROFILE=1, so a slow heartbeat can be traced on the worker.
type probeProfiler struct {
	on    bool
	start time.Time
	steps []string
}

func newProbeProfiler() *probeProfiler {
	return &probeProfiler{on: os.Getenv("TAKT_PROBE_PROFILE") == "1", start: time.Now()}
}

func (p *probeProfiler) step(name string, fn func()) {
	if !p.on {
		fn()
		return
	}
	t0 := time.Now()
	fn()
	p.steps = append(p.steps, fmt.Sprintf("%s=%dms", name, time.Since(t0).Milliseconds()))
}

func (p *probeProfiler) done() {
	if p.on {
		fmt.Fprintf(os.Stderr, "probe profile: total=%dms %s\n", time.Since(p.start).Milliseconds(), strings.Join(p.steps, " "))
	}
}

func appendServiceFeatures(features []string) []string {
	has := map[string]bool{}
	for _, f := range features {
		has[f] = true
	}
	add := func(f string) {
		if !has[f] {
			has[f] = true
			features = append(features, f)
		}
	}
	if _, err := exec.LookPath("pg_ctl"); err == nil {
		add("postgres")
	} else if _, err := exec.LookPath("postgres"); err == nil {
		add("postgres")
	} else if matches, _ := filepath.Glob("/opt/homebrew/opt/postgresql*/bin/pg_ctl"); len(matches) > 0 {
		add("postgres")
	} else if _, err := os.Stat("/opt/homebrew/bin/pg_ctl"); err == nil {
		add("postgres")
	} else if has["docker"] {
		add("postgres")
	}
	for _, bin := range []string{"chromium", "google-chrome", "chrome-headless-shell", "chromium-browser"} {
		if _, err := exec.LookPath(bin); err == nil {
			add("chrome")
			add("browser")
			break
		}
	}
	if !has["chrome"] {
		// A browser Playwright downloaded into its usual cache counts too.
		home, _ := os.UserHomeDir()
		for _, dir := range []string{filepath.Join(home, ".cache", "ms-playwright"), filepath.Join(home, "Library", "Caches", "ms-playwright")} {
			if matches, _ := filepath.Glob(filepath.Join(dir, "chromium*")); len(matches) > 0 {
				add("chrome")
				add("browser")
				break
			}
		}
	}
	return features
}

type redactingWriter struct {
	dst    io.Writer
	values []string
}

func (r *redactingWriter) Write(p []byte) (int, error) {
	if len(r.values) == 0 {
		return r.dst.Write(p)
	}
	redacted := secrets.Redact(string(p), r.values)
	if _, err := r.dst.Write([]byte(redacted)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// RunExec decrypts sealed secrets into memory and runs the job: a shipped
// snapshot in its project's container or a macOS VM, anything else in place.
func RunExec(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if req.JobID != "" {
		req.Env = append(req.Env, "TAKT_JOB_ID="+sanitizeUnit(req.JobID))
	}
	if req.Cores > 0 {
		req.Env = append(req.Env, fmt.Sprintf("TAKT_CORES=%d", req.Cores))
	}
	if req.MemMB > 0 {
		req.Env = append(req.Env, fmt.Sprintf("TAKT_MEM_MB=%d", req.MemMB))
	}
	var secretVals []string
	if req.SealedSecrets != "" {
		envMap, err := secrets.Open("", req.SealedSecrets)
		if err != nil {
			return ExecResult{ExitCode: 1, InfraError: "decrypt secrets: " + err.Error()}
		}
		for k, v := range envMap {
			req.Env = append(req.Env, k+"="+v)
			if len(v) >= 4 {
				secretVals = append(secretVals, v)
			}
		}
	}
	wrappedOut := out
	if len(secretVals) > 0 && out != nil {
		wrappedOut = &redactingWriter{dst: out, values: secretVals}
	}
	if req.PrepareCmd != "" && wrappedOut != nil {
		watch := &prepareWatch{w: wrappedOut}
		return watch.verdict(runExec(ctx, req, watch))
	}
	return runExec(ctx, req, wrappedOut)
}

// runExec is RunExec once the secrets are open: it picks the runner.
func runExec(ctx context.Context, req ExecRequest, wrappedOut io.Writer) ExecResult {
	if req.SnapshotRef != "" && req.RepoID != "" {
		if req.Container != nil {
			return runContainerJob(ctx, req, wrappedOut)
		}
		if runtime.GOOS == "darwin" {
			return runMacJob(ctx, req, wrappedOut)
		}
		if runtime.GOOS == "windows" {
			if windowsVMsWanted() && inWindowsVM(req) {
				return runWindowsJob(ctx, req, wrappedOut) // the host's SSH fallback, as on Linux
			}
			return runNativeWindowsJob(ctx, req, wrappedOut) // natively, or a Windows job's own worker in its VM
		}
		if asksForWindows(req.Features) {
			return runWindowsJob(ctx, req, wrappedOut) // the host's SSH fallback
		}
		// Takt runs a shipped job only in its project's image or a VM.
		return ExecResult{ExitCode: 1, InfraError: "no image to run this job in: Takt runs jobs in the project's container, a macOS or Windows VM, or --here"}
	}

	// In place: a --here job, or `takt run` while the coordinator is down.
	runStart := time.Now()
	res := Exec(ctx, req, wrappedOut)
	res.RunSec = time.Since(runStart).Seconds()
	return res
}

// runMacJob checks the snapshot out and runs the job in a fresh macOS VM.
func runMacJob(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if !macOSVMsOn() {
		return ExecResult{ExitCode: 1, InfraError: "macOS VMs are off on this Mac"}
	}
	if !macVMReady() {
		return ExecResult{ExitCode: 1, InfraError: "macOS VMs aren't ready on this Mac yet"}
	}
	tidyBeforeJob(out) // a VM clone needs room
	workDir, err := gitship.WorkerCheckout("", req.RepoID, req.RemoteGitURL, req.SnapshotRef, req.JobID)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "git checkout: " + err.Error()}
	}
	if err := gitship.SetBase("", req.RepoID, req.RemoteGitURL, req.BaseRef, req.BaseBranch, workDir); err != nil {
		fmt.Fprintf(out, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
	}
	req.WorkDir = workDir
	if req.WorkSubdir != "" {
		if sub := filepath.Clean(req.WorkSubdir); !filepath.IsAbs(sub) && !strings.HasPrefix(sub, "..") {
			req.WorkDir = filepath.Join(workDir, sub)
		}
	}
	return runInMacVM(ctx, req, workDir, out)
}

// runContainerJob checks the snapshot out as a repository of its own and
// runs the job in the project's container, then pushes any code it changed.
func runContainerJob(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if runtime.GOOS == "windows" {
		// Windows checks the job out in its WSL distro, on the distro's disk.
		return runContainerInWSL(ctx, req, out)
	}
	repoRoot, objects, err := gitship.WorkerClone("", req.RepoID, req.RemoteGitURL, req.SnapshotRef, req.JobID)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "git checkout: " + err.Error()}
	}
	if err := gitship.SetBase("", req.RepoID, req.RemoteGitURL, req.BaseRef, req.BaseBranch, repoRoot); err != nil {
		fmt.Fprintf(out, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
	}
	req.WorkDir = repoRoot
	if req.WorkSubdir != "" {
		if sub := filepath.Clean(req.WorkSubdir); !filepath.IsAbs(sub) && !strings.HasPrefix(sub, "..") {
			req.WorkDir = filepath.Join(repoRoot, sub)
		}
	}
	req.objectsDir = objects
	var res ExecResult
	if runtime.GOOS == "darwin" && !linuxVMOn() {
		res = ExecResult{ExitCode: 1, InfraError: "the Linux VM for containers is off on this Mac"}
	} else if runtime.GOOS == "darwin" {
		res = runContainerInLinuxVM(ctx, req, repoRoot, out) // a Mac's Linux jobs run in its VM
	} else {
		res = runInContainer(ctx, req, repoRoot, out)
	}
	return res
}

func formatMemCap(mb int) string {
	if mb >= 1024 && mb%1024 == 0 {
		return fmt.Sprintf("%dG", mb/1024)
	}
	if mb >= 1024 {
		return fmt.Sprintf("%.1fG", float64(mb)/1024.0)
	}
	return fmt.Sprintf("%dM", mb)
}

func sanitizeUnit(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// RunCLI handles `takt worker <probe|exec|stop>`.
func RunCLI(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: takt worker <probe|exec|stop>")
		return 2
	}
	switch args[0] {
	case "join":
		return runJoin(args[1:])
	case "stay-awake":
		return stayAwake()
	case "interactive", "desktop": // desktop: its name before Interactive, for one release
		return runInteractiveCLI(args[1:])
	case "send-wake":
		// Wake a machine on this machine's network for the coordinator.
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: takt worker send-wake <mac> <broadcast>")
			return 2
		}
		if err := power.Wake(args[1], args[2], "255.255.255.255"); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker send-wake:", err)
			return 1
		}
		return 0
	case "sleep":
		return runSleep(len(args) > 1 && args[1] == "--now")
	case "version":
		fmt.Println(model.BuildVersion)
		return 0
	case "fetch-canary":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: takt worker fetch-canary <version>")
			return 2
		}
		if err := FetchCanary(args[1]); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker fetch-canary:", err)
			return 1
		}
		return 0
	case "vm-container":
		return runVMContainer()
	case "capabilities":
		return runCapabilitiesCLI(args[1:])
	case "tidy-disk":
		return runTidyDiskCLI()
	case "windows-image":
		return runWindowsImageCLI(args[1:])
	case "windows-run":
		return runWindowsRunCLI(args[1:])
	case "windows-vm":
		return runWindowsVMCLI(args[1:])
	case "ephemeral":
		return runEphemeral(args[1:])
	case "push-image":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: takt worker push-image <request file>")
			return 2
		}
		return runPushImage(args[1])
	case "serve":
		return runServe()
	case "supervise":
		return runSupervise()
	case "receive-bundle":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: takt worker receive-bundle <repo-id> <ref> < bundle")
			return 2
		}
		if err := receiveBundle(args[1], args[2], os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker receive-bundle:", err)
			return 1
		}
		return 0
	case "collect-artifacts":
		if len(args) < 4 {
			fmt.Fprintln(os.Stderr, "usage: takt worker collect-artifacts <repo-id> <job-id> <work-dir> <pattern>...")
			return 2
		}
		if err := collectArtifacts(args[1], args[2], args[3], args[4:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker collect-artifacts:", err)
			return 1
		}
		return 0
	case "probe":
		// takt worker probe [name] [ssh-host] [--fresh-power]
		name, host, fresh := "", "", false
		var pos []string
		for _, a := range args[1:] {
			if a == "--fresh-power" {
				fresh = true
			} else {
				pos = append(pos, a)
			}
		}
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			host = pos[1]
		}
		m := ProbeWith(name, host, fresh)
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(m)
		return 0
	case "exec":
		var req ExecRequest
		var raw []byte
		var err error
		if len(args) >= 3 && args[1] == "--b64" {
			raw, err = base64.StdEncoding.DecodeString(args[2])
		} else {
			raw, err = io.ReadAll(os.Stdin)
		}
		raw = bytes.TrimPrefix(bytes.TrimSpace(raw), []byte{0xEF, 0xBB, 0xBF})
		if err != nil || json.Unmarshal(raw, &req) != nil {
			fmt.Fprintln(os.Stderr, "worker exec: invalid JSON request on stdin")
			return 2
		}
		res := RunExec(context.Background(), req, os.Stdout)
		b, _ := json.Marshal(res)
		fmt.Fprintf(os.Stderr, "\n__TAKT_RESULT__%s\n", string(b))
		return res.ExitCode
	case "start":
		// A Mac woken by network packet can stay in a dark wake, which macOS
		// ends by sleeping mid-job; starting a job makes it a full wake.
		stayAwake()
		var req ExecRequest
		var raw []byte
		var err error
		if len(args) >= 3 && args[1] == "--b64" {
			raw, err = base64.StdEncoding.DecodeString(args[2])
		} else {
			raw, err = io.ReadAll(os.Stdin)
		}
		raw = bytes.TrimPrefix(bytes.TrimSpace(raw), []byte{0xEF, 0xBB, 0xBF})
		if err != nil || json.Unmarshal(raw, &req) != nil {
			fmt.Fprintln(os.Stderr, "worker start: invalid JSON request on stdin")
			return 2
		}
		if err := StartDetached(req); err != nil {
			fmt.Fprintf(os.Stderr, "worker start: %v\n", err)
			return 1
		}
		return 0
	case "run-detached":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "worker run-detached: missing job dir")
			return 2
		}
		return RunDetached(args[1])
	case "attach":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: takt worker attach <job-id> <attempt> [offset]")
			return 2
		}
		attempt, _ := strconv.Atoi(args[2])
		var offset int64
		if len(args) >= 4 {
			offset, _ = strconv.ParseInt(args[3], 10, 64)
		}
		res, ok := Attach(context.Background(), args[1], attempt, offset, os.Stdout)
		if !ok {
			return 130
		}
		b, _ := json.Marshal(res)
		fmt.Fprintf(os.Stderr, "\n__TAKT_RESULT__%s\n", string(b))
		return res.ExitCode
	case "refresh-probe-cache":
		RefreshStaticProbe()
		return 0
	case "reap":
		var in struct {
			Keep     []string `json:"keep"`
			GraceSec int      `json:"grace_sec"`
			Owner    string   `json:"owner"`
		}
		raw, err := io.ReadAll(os.Stdin)
		if err != nil || json.Unmarshal(bytes.TrimSpace(raw), &in) != nil {
			fmt.Fprintln(os.Stderr, "worker reap: invalid JSON request on stdin")
			return 2
		}
		keep := map[string]bool{}
		for _, k := range in.Keep {
			keep[k] = true
		}
		res := Reap(keep, time.Duration(in.GraceSec)*time.Second, in.Owner)
		_ = json.NewEncoder(os.Stdout).Encode(res)
		return 0
	case "stop":
		if len(args) < 2 || Stop(args[1]) != nil {
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "worker: unknown subcommand %q\n", args[0])
		return 2
	}
}

// ParseResultMarker extracts ExecResult from stderr emitted by `takt worker exec`.
func ParseResultMarker(stderr string) (ExecResult, bool) {
	sc := bufio.NewScanner(strings.NewReader(stderr))
	var last string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "__TAKT_RESULT__") {
			last = strings.TrimPrefix(line, "__TAKT_RESULT__")
		}
	}
	if last == "" {
		return ExecResult{}, false
	}
	var res ExecResult
	if err := json.Unmarshal([]byte(last), &res); err != nil {
		return ExecResult{}, false
	}
	return res, true
}
