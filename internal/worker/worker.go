package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/model"
)

// ExecRequest is passed to `takt worker exec` as JSON on stdin or in-process.
type ExecRequest struct {
	JobID      string         `json:"job_id"`
	Attempt    int            `json:"attempt,omitempty"`
	Command    string         `json:"command"`
	WorkDir    string         `json:"work_dir,omitempty"`
	Cores      int            `json:"cores"`
	MemMB      int            `json:"mem_mb"`
	Priority   model.Priority `json:"priority"`
	TimeoutSec int            `json:"timeout_sec,omitempty"`
	Env        []string       `json:"env,omitempty"`
}

// ExecResult is the final status of a worker execution.
type ExecResult struct {
	ExitCode   int    `json:"exit_code"`
	PeakMemMB  int    `json:"peak_mem_mb"`
	InfraError string `json:"infra_error,omitempty"`
}

// Probe collects live machine specs, free memory, PSI, GPUs, and features.
func Probe(name, sshHost string) model.Machine {
	if name == "" {
		h, _ := os.Hostname()
		name = strings.Split(h, ".")[0]
	}
	m := model.Machine{
		Name:        name,
		SSHHost:     sshHost,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Cores:       runtime.NumCPU(),
		Online:      true,
		LastProbeAt: time.Now(),
	}
	m.MemTotalMB, m.MemAvailMB, m.MemPSI = probeMemory()
	m.FreeDiskGB = probeFreeDiskGB()
	m.GPUs = probeGPUs()
	m.Features = probeFeatures()
	if sshHost == "local" {
		m.Features = append(m.Features, "local")
	}
	return m
}

func probeMemory() (totalMB, availMB int, psi float64) {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				kb, _ := strconv.Atoi(fields[1])
				switch fields[0] {
				case "MemTotal:":
					totalMB = kb / 1024
				case "MemAvailable:":
					availMB = kb / 1024
				}
			}
		}
		if data, err := os.ReadFile("/proc/pressure/memory"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "some ") {
					for _, tok := range strings.Fields(line) {
						if strings.HasPrefix(tok, "avg10=") {
							psi, _ = strconv.ParseFloat(strings.TrimPrefix(tok, "avg10="), 64)
						}
					}
				}
			}
		}
		return
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			b, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
			totalMB = int(b / (1024 * 1024))
		}
		if out, err := exec.Command("vm_stat").Output(); err == nil {
			var pageSize, free, inactive, spec, purge int64
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "page size of") {
					fields := strings.Fields(line)
					for i, f := range fields {
						if f == "of" && i+1 < len(fields) {
							pageSize, _ = strconv.ParseInt(strings.Trim(fields[i+1], ".()"), 10, 64)
						}
					}
				}
				parsePages := func(prefix string) int64 {
					if !strings.HasPrefix(line, prefix) {
						return 0
					}
					v := strings.TrimSpace(strings.TrimPrefix(line, prefix))
					v = strings.TrimRight(v, ".")
					n, _ := strconv.ParseInt(v, 10, 64)
					return n
				}
				free += parsePages("Pages free:")
				inactive += parsePages("Pages inactive:")
				spec += parsePages("Pages speculative:")
				purge += parsePages("Pages purgeable:")
			}
			if pageSize > 0 {
				availMB = int(((free + inactive + spec + purge) * pageSize) / (1024 * 1024))
			}
		}
	}
	return
}

func probeFreeDiskGB() int {
	var st syscall.Statfs_t
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/"
	}
	if err := syscall.Statfs(home, &st); err != nil {
		return 0
	}
	return int((st.Bavail * uint64(st.Bsize)) / (1024 * 1024 * 1024))
}

func probeGPUs() []model.GPU {
	out, err := exec.Command("nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits").Output()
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
		gpus = append(gpus, model.GPU{
			Vendor: "nvidia",
			Model:  strings.TrimSpace(parts[0]),
			MemMB:  mem,
		})
	}
	return gpus
}

func probeFeatures() []string {
	feats := []string{runtime.GOOS, runtime.GOARCH}
	probes := map[string]string{
		"kvm":           "test -w /dev/kvm",
		"docker":        "command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1",
		"cuda":          "command -v nvidia-smi >/dev/null 2>&1",
		"nvenc":         "command -v nvidia-smi >/dev/null 2>&1",
		"xcode":         "xcode-select -p >/dev/null 2>&1",
		"ios-simulator": "xcrun simctl list devices >/dev/null 2>&1",
		"ruby":          "command -v ruby >/dev/null 2>&1 || test -x \"$HOME/.local/share/mise/shims/ruby\"",
		"go":            "command -v go >/dev/null 2>&1",
		"node":          "command -v node >/dev/null 2>&1 || test -x \"$HOME/.local/share/mise/shims/node\"",
	}
	for name, cmdStr := range probes {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := exec.CommandContext(ctx, "sh", "-c", cmdStr).Run()
		cancel()
		if err == nil {
			feats = append(feats, name)
		}
	}
	return feats
}

func hasSystemdUser() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return false
	}
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// Exec runs a command under native OS resource limits and streams output to out.
func Exec(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if req.TimeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSec)*time.Second)
		defer cancel()
	}

	var cmd *exec.Cmd
	unit := fmt.Sprintf("takt-%s-r%d", sanitizeUnit(req.JobID), req.Attempt)
	usedSystemd := false

	shellCmd := req.Command
	if runtime.GOOS == "linux" && hasSystemdUser() {
		usedSystemd = true
		weight := req.Cores * 100
		if weight < 50 {
			weight = 100
		}
		if req.Priority <= model.PriorityExplore {
			weight = 25
		}
		args := []string{
			"--user", "--scope", "--quiet", "--collect",
			"--slice=takt-jobs.slice",
			"--unit=" + unit,
			"-p", fmt.Sprintf("CPUWeight=%d", weight),
		}
		if req.MemMB > 0 {
			args = append(args, "-p", fmt.Sprintf("MemoryMax=%dM", req.MemMB))
		}
		args = append(args, "--", "sh", "-c", shellCmd)
		cmd = exec.CommandContext(ctx, "systemd-run", args...)
	} else if runtime.GOOS == "darwin" && req.Priority <= model.PriorityExplore {
		cmd = exec.CommandContext(ctx, "taskpolicy", "-b", "sh", "-c", shellCmd)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", shellCmd)
	}

	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	env := os.Environ()
	// Ensure mise shims are on PATH for non-login shells.
	if home, err := os.UserHomeDir(); err == nil {
		shims := filepath.Join(home, ".local", "share", "mise", "shims")
		if _, err := os.Stat(shims); err == nil {
			env = append(env, "PATH="+shims+":"+os.Getenv("PATH"))
		}
	}
	cmd.Env = append(env, req.Env...)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	err := cmd.Run()
	res := ExecResult{}
	if cmd.ProcessState != nil {
		if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
			if runtime.GOOS == "darwin" {
				res.PeakMemMB = int(ru.Maxrss / (1024 * 1024))
			} else {
				res.PeakMemMB = int(ru.Maxrss / 1024)
			}
		}
	}
	if usedSystemd {
		if peak := readCgroupPeakMB(unit); peak > res.PeakMemMB {
			res.PeakMemMB = peak
		}
	}
	if err == nil {
		return res
	}
	if ctx.Err() == context.DeadlineExceeded {
		res.ExitCode = 124
		res.InfraError = "timeout"
		return res
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		res.ExitCode = exitErr.ExitCode()
		if res.ExitCode == 137 || res.ExitCode == 143 {
			res.InfraError = fmt.Sprintf("signal exit %d", res.ExitCode)
		}
		return res
	}
	res.ExitCode = 1
	res.InfraError = err.Error()
	return res
}

// Freeze pauses a running job on Linux using cgroup.freeze + memory.reclaim.
func Freeze(jobID string) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("cgroup freeze only supported on linux")
	}
	cg := cgroupPath("takt-" + sanitizeUnit(jobID))
	if err := os.WriteFile(filepath.Join(cg, "cgroup.freeze"), []byte("1"), 0o644); err != nil {
		return err
	}
	// Push frozen pages to swap so preemption frees real RAM without killing work.
	_ = os.WriteFile(filepath.Join(cg, "memory.reclaim"), []byte("max"), 0o644)
	return nil
}

// Thaw resumes a frozen Linux cgroup job.
func Thaw(jobID string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	cg := cgroupPath("takt-" + sanitizeUnit(jobID))
	return os.WriteFile(filepath.Join(cg, "cgroup.freeze"), []byte("0"), 0o644)
}

// Stop terminates a job's systemd scope on Linux.
func Stop(jobID string) error {
	if hasSystemdUser() {
		return exec.Command("systemctl", "--user", "stop", "takt-"+sanitizeUnit(jobID)+".scope").Run()
	}
	return nil
}

func cgroupPath(unit string) string {
	uid := os.Getuid()
	return fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/takt-jobs.slice/%s.scope", uid, uid, unit)
}

func readCgroupPeakMB(unit string) int {
	data, err := os.ReadFile(filepath.Join(cgroupPath(unit), "memory.peak"))
	if err != nil {
		return 0
	}
	b, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return int(b / (1024 * 1024))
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
		raw, err := io.ReadAll(os.Stdin)
		if err != nil || json.Unmarshal(bytes.TrimSpace(raw), &req) != nil {
			fmt.Fprintln(os.Stderr, "worker exec: invalid JSON request on stdin")
			return 2
		}
		res := Exec(context.Background(), req, os.Stdout)
		// Emit structured result marker on final line for the coordinator to parse.
		b, _ := json.Marshal(res)
		fmt.Fprintf(os.Stderr, "\n__TAKT_RESULT__%s\n", string(b))
		return res.ExitCode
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
