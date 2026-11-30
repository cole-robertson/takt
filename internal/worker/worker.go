package worker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"takt.now/takt/internal/secrets"
)

// ExecRequest is passed to `takt worker exec` as JSON on stdin or in-process.
type ExecRequest struct {
	JobID         string           `json:"job_id"`
	Attempt       int              `json:"attempt,omitempty"`
	Features      []string         `json:"features,omitempty"`       // what the job asked for (picks a macOS VM image)
	CanaryVersion string           `json:"canary_version,omitempty"` // run with this staged build (deploy canary)
	Command       string           `json:"command"`
	WorkDir       string           `json:"work_dir,omitempty"`
	WorkSubdir    string           `json:"work_subdir,omitempty"`
	Cores         int              `json:"cores"`
	MemMB         int              `json:"mem_mb"`
	SidecarMemMB  int              `json:"sidecar_mem_mb,omitempty"` // cap for each compose sidecar that sets no limit
	Priority      model.Priority   `json:"priority"`
	TimeoutSec    int              `json:"timeout_sec,omitempty"`
	Env           []string         `json:"env,omitempty"`
	SealedSecrets string           `json:"sealed_secrets,omitempty"` // NaCl sealed box to this worker's PubKey
	RepoID        string           `json:"repo_id,omitempty"`
	SnapshotRef   string           `json:"snapshot_ref,omitempty"`
	BaseRef       string           `json:"base_ref,omitempty"`
	BaseBranch    string           `json:"base_branch,omitempty"`
	ResultRef     string           `json:"result_ref,omitempty"`
	RemoteGitURL  string           `json:"remote_git_url,omitempty"`
	PrepareCmd    string           `json:"prepare_cmd,omitempty"`
	EnvHash       string           `json:"env_hash,omitempty"`
	Container     *model.Container `json:"container,omitempty"`

	// trackDir is the detached attempt's runtime directory, where the
	// watcher records every process of the job's tree (never serialized).
	trackDir string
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
	PrepareCached bool    `json:"prepare_cached,omitempty"`
	RunSec        float64 `json:"run_sec,omitempty"`
	InfraError    string  `json:"infra_error,omitempty"`
	FailReason    string  `json:"fail_reason,omitempty"`
	ResultCommit  string  `json:"result_commit,omitempty"`
}

// Probe collects live machine specs, free memory, PSI, GPUs, and features.
func Probe(name, sshHost string) model.Machine {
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
		prefetchLive([][]string{append([]string{"ps"}, psSnapshotArgs...), {"vm_stat"}, {"memory_pressure"}, {"netstat", "-ibn"}})
	} else if runtime.GOOS == "linux" {
		prefetchLive([][]string{append([]string{"ps"}, psSnapshotArgs...)})
	}
	prof.step("cpu_load", func() { m.CPUUsePct, m.Load1 = probeCPUAndLoad() })
	prof.step("memory", func() { m.MemTotalMB, m.MemAvailMB, m.MemPSI = probeMemory() })
	prof.step("disk", func() { m.FreeDiskGB = probeFreeDiskGB() })
	prof.step("gpus", func() { m.GPUs = probeGPUs() })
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
		m.Tools = append([]string(nil), sp.Tools...)
		m.PkgManager = sp.PkgManager
		m.Docker = sp.Docker
		m.Power = sp.Power
	})
	prof.step("readiness", func() { m.Readiness = readiness(m) })
	if len(m.GPUs) > 0 {
		m.Features = append(m.Features, "gpu", "cuda", "nvenc")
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
		home, _ := os.UserHomeDir()
		if matches, _ := filepath.Glob(filepath.Join(home, "agent-work", "chatwithwork-ci", "browsers", "*", "*", "chrome-headless-shell*")); len(matches) > 0 {
			add("chrome")
			add("browser")
		}
	}
	return features
}

var probedToolBinaries = []string{
	"mutool", "pdftoppm", "pdftotext", "vips", "ffmpeg", "ffprobe", "magick", "soffice", "tesseract", "gs",
	"gitleaks", "shellcheck", "python3", "uv", "psql", "pg_ctl", "sqlite3", "jq", "rg", "gh", "mise",
	"git", "go", "ruby", "bundle", "node", "npm", "pnpm", "bun", "cargo", "rustc", "nix",
	"clang", "gcc", "g++", "cmake", "make", "ninja", "pkg-config", "swift", "zig", "java",
	"gradle", "xcodebuild", "terraform", "ansible", "ansible-playbook", "pandoc", "exiftool", "docker",
}

// CheckTools resolves arbitrary CLI command names on the worker's PATH (including
// ~/.local/bin, mise shims, cargo, nix, homebrew, and login shell PATH) and returns
// the subset of tools that exist.
func CheckTools(tools []string) []string {
	home, _ := os.UserHomeDir()
	extraDirs := []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "share", "mise", "shims"),
		filepath.Join(home, ".cargo", "bin"),
		filepath.Join(home, ".nix-profile", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/nix/var/nix/profiles/default/bin",
	}
	pathEnv := strings.Join(extraDirs, string(os.PathListSeparator)) + string(os.PathListSeparator) + os.Getenv("PATH")
	var found []string
	seen := map[string]bool{}
	for _, t := range tools {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		ok := false
		if _, err := exec.LookPath(t); err == nil {
			ok = true
		} else {
			for _, d := range extraDirs {
				if st, err := os.Stat(filepath.Join(d, t)); err == nil && !st.IsDir() {
					ok = true
					break
				}
			}
		}
		if !ok && runtime.GOOS != "windows" {
			// Fallback: ask login-like POSIX sh with enriched PATH.
			cmd := exec.Command("sh", "-c", "command -v -- \"$1\" >/dev/null 2>&1", "_", t)
			cmd.Env = append(os.Environ(), "PATH="+pathEnv)
			if cmd.Run() == nil {
				ok = true
			}
		}
		if ok {
			seen[t] = true
			found = append(found, t)
		}
	}
	return found
}

func probeTools(features []string) []string {
	home, _ := os.UserHomeDir()
	extraDirs := []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "share", "mise", "shims"),
		filepath.Join(home, ".cargo", "bin"),
		filepath.Join(home, ".nix-profile", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/nix/var/nix/profiles/default/bin",
	}
	hasBin := func(name string) bool {
		if _, err := exec.LookPath(name); err == nil {
			return true
		}
		for _, d := range extraDirs {
			if st, err := os.Stat(filepath.Join(d, name)); err == nil && !st.IsDir() {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, bin := range probedToolBinaries {
		if hasBin(bin) {
			add(bin)
		}
	}
	for _, f := range features {
		if f == "chrome" || f == "browser" {
			add("chrome")
		}
	}
	return out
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

// RunExec decrypts sealed secrets into memory, checks out git snapshot if present,
// runs prepare once per (repo, envHash), executes the job, and pushes code results back.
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

	var prepSec float64
	var prepCached bool
	var baselineStatus string
	if req.SnapshotRef != "" && req.RepoID != "" {
		if req.Container != nil {
			return runContainerJob(ctx, req, wrappedOut)
		}
		workDir, err := gitship.WorkerCheckout("", req.RepoID, req.RemoteGitURL, req.SnapshotRef, req.JobID)
		if err != nil {
			return ExecResult{ExitCode: 1, InfraError: "git checkout: " + err.Error()}
		}
		if err := gitship.SetBase("", req.RepoID, req.RemoteGitURL, req.BaseRef, req.BaseBranch, workDir); err != nil {
			fmt.Fprintf(wrappedOut, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
		}
		req.WorkDir = workDir
		if req.WorkSubdir != "" {
			cleanSub := filepath.Clean(req.WorkSubdir)
			if !filepath.IsAbs(cleanSub) && !strings.HasPrefix(cleanSub, "..") {
				req.WorkDir = filepath.Join(workDir, cleanSub)
			}
		}
		if macVMReady() {
			return runInMacVM(ctx, req, workDir, wrappedOut)
		}
		// Trust all Takt snapshot worktrees in mise (snapshots come from the submitter's trusted repo).
		worktreesDir := filepath.Join(gitship.WorkerCacheDir(), "worktrees")
		if existing := os.Getenv("MISE_TRUSTED_CONFIG_PATHS"); existing != "" {
			req.Env = append(req.Env, "MISE_TRUSTED_CONFIG_PATHS="+worktreesDir+string(os.PathListSeparator)+existing)
		} else {
			req.Env = append(req.Env, "MISE_TRUSTED_CONFIG_PATHS="+worktreesDir)
		}
		// If the repo pins toolchains via mise.toml / .mise.toml / .tool-versions, run `mise install`
		// once per config hash on this worker before [prepare] and the job.
		if miseHash := miseConfigHash(workDir); miseHash != "" {
			if miseBin := findMiseBinary(); miseBin != "" {
				stampDir := filepath.Join(gitship.WorkerCacheDir(), "prepared")
				miseStamp := filepath.Join(stampDir, fmt.Sprintf("%s-mise-%s", req.RepoID, miseHash))
				if _, err := os.Stat(miseStamp); os.IsNotExist(err) {
					t0 := time.Now()
					miseReq := req
					miseReq.WorkDir = workDir
					miseReq.JobID = req.JobID + "-mise"
					miseReq.Command = fmt.Sprintf("%q install -y", miseBin)
					miseRes := Exec(ctx, miseReq, wrappedOut)
					prepSec += time.Since(t0).Seconds()
					if miseRes.ExitCode != 0 {
						miseRes.PrepareSec = prepSec
						return miseRes
					}
					_ = os.MkdirAll(stampDir, 0o755)
					_ = os.WriteFile(miseStamp, []byte("ok\n"), 0o644)
				}
			}
		}
		// Give Rust snapshot builds a persistent per-worker incremental target cache
		// (using /mnt/scratch-disk when available, like mbx on chalk, otherwise ~/.cache/takt).
		hasCargo := false
		if _, err := os.Stat(filepath.Join(workDir, "Cargo.toml")); err == nil {
			hasCargo = true
		}
		if hasCargo && !hasEnvKey(req.Env, "PATH") && !hasEnvKey(req.Env, "CARGO_TARGET_DIR") && os.Getenv("CARGO_TARGET_DIR") == "" {
			if mbxPath := mbxHostPath(ctx, os.Getenv("PATH")); mbxPath != "" {
				// mbx manages target/ in its shared, budgeted cache.
				req.Env = append(req.Env, "PATH="+mbxPath)
				hasCargo = false
			}
		}
		if hasCargo && !hasEnvKey(req.Env, "CARGO_TARGET_DIR") && os.Getenv("CARGO_TARGET_DIR") == "" {
			cargoDir := filepath.Join(gitship.WorkerCacheDir(), "cargo-target", req.RepoID)
			if st, serr := os.Stat("/mnt/scratch-disk"); serr == nil && st.IsDir() {
				scratchDir := filepath.Join("/mnt/scratch-disk", "takt-cargo", req.RepoID)
				evictScratch(out)
				if os.MkdirAll(scratchDir, 0o755) == nil {
					cargoDir = scratchDir
					touchCache(scratchDir)
				}
			}
			_ = os.MkdirAll(cargoDir, 0o755)
			req.Env = append(req.Env, "CARGO_TARGET_DIR="+cargoDir)
		}
		if req.PrepareCmd != "" {
			stampDir := filepath.Join(gitship.WorkerCacheDir(), "prepared")
			stampFile := filepath.Join(stampDir, fmt.Sprintf("%s-%s", req.RepoID, req.EnvHash))
			if _, err := os.Stat(stampFile); os.IsNotExist(err) {
				t0 := time.Now()
				prepReq := req
				prepReq.WorkDir = workDir
				prepReq.JobID = req.JobID + "-prep"
				prepReq.Command = req.PrepareCmd
				prepRes := Exec(ctx, prepReq, wrappedOut)
				prepSec += time.Since(t0).Seconds()
				if prepRes.ExitCode != 0 {
					prepRes.PrepareSec = prepSec
					return prepRes
				}
				_ = os.MkdirAll(stampDir, 0o755)
				_ = os.WriteFile(stampFile, []byte("ok\n"), 0o644)
			} else {
				prepCached = true
			}
		}
		baselineStatus = gitship.WorktreeStatus(req.WorkDir)
	}

	runStart := time.Now()
	res := Exec(ctx, req, wrappedOut)
	res.RunSec = time.Since(runStart).Seconds()
	res.PrepareSec = prepSec
	res.PrepareCached = prepCached
	if res.ExitCode == 0 && req.ResultRef != "" && req.RemoteGitURL != "" && req.WorkDir != "" {
		if sha, err := gitship.WorkerCommitResultSince(req.WorkDir, req.RemoteGitURL, req.ResultRef, baselineStatus); err == nil && sha != "" {
			res.ResultCommit = sha
		}
	}
	return res
}

// runContainerJob checks the snapshot out as a repository of its own and
// runs the job in the project's container, then pushes any code it changed.
func runContainerJob(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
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
	baseline := gitship.WorktreeStatus(repoRoot)
	var res ExecResult
	if runtime.GOOS == "darwin" {
		res = runContainerInLinuxVM(ctx, req, repoRoot, out) // a Mac's Linux jobs run in its VM
	} else {
		res = runInContainer(ctx, req, repoRoot, out)
	}
	if res.ExitCode == 0 && req.ResultRef != "" && req.RemoteGitURL != "" {
		if sha, err := gitship.WorkerCommitResultSince(repoRoot, req.RemoteGitURL, req.ResultRef, baseline); err == nil && sha != "" {
			res.ResultCommit = sha
		}
	}
	return res
}

func probeGPUs() []model.GPU {
	if runtime.GOOS == "darwin" {
		return nil // no NVIDIA driver on macOS; skip the PATH search for nvidia-smi
	}
	out, err := exec.Command("nvidia-smi", "--query-gpu=name,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw,fan.speed", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	var gpus []model.GPU
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		mem, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
		var used, util, temp, power, fan int
		if len(parts) >= 3 {
			used, _ = strconv.Atoi(strings.TrimSpace(parts[2]))
		}
		if len(parts) >= 4 {
			util, _ = strconv.Atoi(strings.TrimSpace(parts[3]))
		}
		if len(parts) >= 5 {
			temp, _ = strconv.Atoi(strings.TrimSpace(parts[4]))
		}
		if len(parts) >= 6 {
			if pf, err := strconv.ParseFloat(strings.TrimSpace(parts[5]), 64); err == nil {
				power = int(pf + 0.5)
			}
		}
		if len(parts) >= 7 {
			fan, _ = strconv.Atoi(strings.TrimSpace(parts[6]))
		}
		gpus = append(gpus, model.GPU{
			Vendor:    "nvidia",
			Model:     strings.TrimSpace(parts[0]),
			MemMB:     mem,
			MemUsedMB: used,
			UtilPct:   util,
			TempC:     temp,
			PowerW:    power,
			FanPct:    fan,
		})
	}
	return gpus
}

func findMiseBinary() string {
	if p, err := exec.LookPath("mise"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, cand := range []string{
		filepath.Join(home, ".local", "bin", "mise"),
		"/opt/homebrew/bin/mise",
		"/usr/local/bin/mise",
		"/usr/bin/mise",
	} {
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}

func miseConfigHash(workDir string) string {
	h := sha256.New()
	found := false
	for _, name := range []string{"mise.toml", ".mise.toml", ".tool-versions"} {
		if data, err := os.ReadFile(filepath.Join(workDir, name)); err == nil {
			found = true
			h.Write([]byte(name))
			h.Write([]byte{0})
			h.Write(data)
			h.Write([]byte{0})
		}
	}
	if !found {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func hasEnvKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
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

// RunCLI handles `takt worker <probe|exec|freeze|thaw|stop>`.
func RunCLI(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: takt worker <probe|exec|freeze|thaw|stop>")
		return 2
	}
	switch args[0] {
	case "join":
		return runJoin(args[1:])
	case "stay-awake":
		return stayAwake()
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
		return runSleep()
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
	case "serve":
		return runServe()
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
		name, host := "", ""
		if len(args) > 1 {
			name = args[1]
		}
		if len(args) > 2 {
			host = args[2]
		}
		m := Probe(name, host)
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
		res := Reap(keep, time.Duration(in.GraceSec)*time.Second)
		_ = json.NewEncoder(os.Stdout).Encode(res)
		return 0
	case "check-tools":
		found := CheckTools(args[1:])
		_ = json.NewEncoder(os.Stdout).Encode(found)
		return 0
	case "freeze":
		if len(args) < 2 || Freeze(args[1]) != nil {
			return 1
		}
		return 0
	case "thaw":
		if len(args) < 2 || Thaw(args[1]) != nil {
			return 1
		}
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
