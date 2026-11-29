//go:build !windows

package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"takt.now/takt/internal/model"
)

var (
	cpuSampleMu  sync.Mutex
	prevCPUTotal uint64
	prevCPUIdle  uint64
)

func probeCPUAndLoad() (cpuPct float64, load1 float64) {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/loadavg"); err == nil {
			fields := strings.Fields(string(data))
			if len(fields) >= 1 {
				load1, _ = strconv.ParseFloat(fields[0], 64)
			}
		}
		if data, err := os.ReadFile("/proc/stat"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "cpu ") {
					fields := strings.Fields(line)[1:]
					var total, idle uint64
					for i, f := range fields {
						v, _ := strconv.ParseUint(f, 10, 64)
						total += v
						if i == 3 || i == 4 { // idle + iowait
							idle += v
						}
					}
					cpuSampleMu.Lock()
					if prevCPUTotal > 0 && total > prevCPUTotal {
						dt := float64(total - prevCPUTotal)
						di := float64(idle - prevCPUIdle)
						cpuPct = ((dt - di) / dt) * 100.0
						if cpuPct < 0 {
							cpuPct = 0
						} else if cpuPct > 100 {
							cpuPct = 100
						}
					} else if cores := float64(runtime.NumCPU()); cores > 0 && load1 > 0 {
						cpuPct = (load1 / cores) * 100.0
						if cpuPct > 100 {
							cpuPct = 100
						}
					}
					prevCPUTotal = total
					prevCPUIdle = idle
					cpuSampleMu.Unlock()
					break
				}
			}
		}
		return
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output(); err == nil {
			s := strings.Trim(strings.TrimSpace(string(out)), "{}")
			fields := strings.Fields(s)
			if len(fields) >= 1 {
				load1, _ = strconv.ParseFloat(fields[0], 64)
			}
		}
		if out, err := exec.Command("ps", "-A", "-o", "%cpu").Output(); err == nil {
			var sum float64
			for _, line := range strings.Split(string(out), "\n")[1:] {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line), 64); err == nil {
					sum += v
				}
			}
			if cores := float64(runtime.NumCPU()); cores > 0 {
				cpuPct = sum / cores
				if cpuPct > 100 {
					cpuPct = 100
				}
			}
		}
	}
	return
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
					v := strings.TrimRight(strings.TrimSpace(strings.TrimPrefix(line, prefix)), ".")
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
		// macOS memory_pressure accounts for reclaimable file-backed cache like the kernel does.
		if totalMB > 0 {
			if out, err := exec.Command("memory_pressure").Output(); err == nil {
				if pct := parseDarwinMemoryPressurePct(string(out)); pct > 0 {
					mpAvail := totalMB * pct / 100
					if mpAvail > availMB {
						availMB = mpAvail
					}
				}
			}
			// Keep desktop floor (1.5 GB) plus active coding-agent sessions' RSS protected on macOS.
			agentRSS := probeAgentSessionRSSMB()
			reserve := 1536 + agentRSS
			if maxAvail := totalMB - reserve; maxAvail > 0 && availMB > maxAvail {
				availMB = maxAvail
			}
		}
	}
	return
}

func probeAgentSessionRSSMB() int {
	out, err := exec.Command("ps", "-A", "-o", "comm=,rss=").Output()
	if err != nil {
		return 0
	}
	var kb int64
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		rss, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
		if err != nil {
			continue
		}
		name := strings.ToLower(filepath.Base(strings.Join(fields[:len(fields)-1], " ")))
		for _, k := range []string{"claude", "codex", "agy", "antigravity", "herdr", "cursor-agent", "gemini", "copilot", "opencode", "grok"} {
			if name == k || strings.HasPrefix(name, k+"-") {
				kb += rss
				break
			}
		}
	}
	return int(kb / 1024)
}

func parseDarwinMemoryPressurePct(out string) int {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "System-wide memory free percentage:") {
			parts := strings.Split(line, ":")
			if len(parts) == 2 {
				s := strings.TrimSuffix(strings.TrimSpace(parts[1]), "%")
				if pct, err := strconv.Atoi(s); err == nil && pct >= 0 && pct <= 100 {
					return pct
				}
			}
		}
	}
	return 0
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
	return int((uint64(st.Bavail) * uint64(st.Bsize)) / (1024 * 1024 * 1024))
}

func probeFeatures() []string {
	feats := []string{runtime.GOOS, runtime.GOARCH}
	probes := map[string]string{
		"kvm":           "test -w /dev/kvm",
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
			args = append(args, "-p", fmt.Sprintf("MemoryMax=%dM", req.MemMB), "-p", fmt.Sprintf("MemorySwapMax=%dM", req.MemMB))
		}
		args = append(args, "--", "sh", "-c", shellCmd)
		cmd = exec.CommandContext(ctx, "systemd-run", args...)
	} else if runtime.GOOS == "darwin" && req.Priority <= model.PriorityExplore {
		cmd = exec.CommandContext(ctx, "taskpolicy", "-b", "sh", "-c", shellCmd)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", shellCmd)
	}

	if req.WorkDir != "" {
		st, err := os.Stat(req.WorkDir)
		if err != nil || !st.IsDir() {
			msg := fmt.Sprintf("working directory does not exist: %s", req.WorkDir)
			if out != nil {
				fmt.Fprintln(out, "takt worker:", msg)
			}
			return ExecResult{ExitCode: 2, InfraError: msg}
		}
		cmd.Dir = req.WorkDir
	}
	env := os.Environ()
	if home, err := os.UserHomeDir(); err == nil {
		extra := []string{
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, ".nix-profile", "bin"),
			"/opt/homebrew/bin",
			"/usr/local/bin",
			"/nix/var/nix/profiles/default/bin",
		}
		var present []string
		for _, d := range extra {
			if st, err := os.Stat(d); err == nil && st.IsDir() {
				present = append(present, d)
			}
		}
		if len(present) > 0 {
			env = append(env, "PATH="+strings.Join(present, ":")+":"+os.Getenv("PATH"))
		}
	}
	if req.Cores > 0 {
		env = append(env, fmt.Sprintf("TAKT_CORES=%d", req.Cores))
	}
	if req.MemMB > 0 {
		env = append(env, fmt.Sprintf("TAKT_MEM_MB=%d", req.MemMB))
	}
	cmd.Env = append(env, req.Env...)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	startTime := time.Now()
	var err error
	var memKilled bool
	var peakWatchMB int
	var peakWatchCores float64
	if err = cmd.Start(); err != nil {
		return ExecResult{ExitCode: 1, InfraError: err.Error()}
	}
	doneWatch := make(chan struct{})
	var watchWG sync.WaitGroup
	pgid := cmd.Process.Pid
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		var prevUsec int64
		var prevAt time.Time
		for {
			select {
			case <-doneWatch:
				return
			case now := <-t.C:
				if usedSystemd {
					if usec := readCgroupCPUUsec(unit); usec > 0 {
						if prevUsec > 0 && usec > prevUsec {
							dt := now.Sub(prevAt).Seconds()
							if dt > 0.1 {
								cores := (float64(usec-prevUsec) / 1e6) / dt
								if cores > peakWatchCores {
									peakWatchCores = cores
								}
							}
						}
						prevUsec = usec
						prevAt = now
					}
				} else {
					rssMB, cpuCores := processGroupStats(pgid)
					if rssMB > peakWatchMB {
						peakWatchMB = rssMB
					}
					if cpuCores > peakWatchCores {
						peakWatchCores = cpuCores
					}
					if req.MemMB > 0 && rssMB > req.MemMB {
						memKilled = true
						_ = syscall.Kill(-pgid, syscall.SIGKILL)
						return
					}
				}
			}
		}
	}()
	err = cmd.Wait()
	close(doneWatch)
	watchWG.Wait()

	wallSec := time.Since(startTime).Seconds()
	if wallSec < 0.05 {
		wallSec = 0.05
	}
	res := ExecResult{}
	if cmd.ProcessState != nil {
		if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
			if runtime.GOOS == "darwin" {
				res.PeakMemMB = int(ru.Maxrss / (1024 * 1024))
			} else {
				res.PeakMemMB = int(ru.Maxrss / 1024)
			}
			cpuSec := float64(ru.Utime.Sec) + float64(ru.Utime.Usec)/1e6 + float64(ru.Stime.Sec) + float64(ru.Stime.Usec)/1e6
			if cpuSec > 0 {
				res.AvgCPUCores = float64(int((cpuSec/wallSec)*10+0.5)) / 10.0
			}
		}
	}
	if peakWatchMB > res.PeakMemMB {
		res.PeakMemMB = peakWatchMB
	}
	if usedSystemd {
		if peak := readCgroupPeakMB(unit); peak > res.PeakMemMB {
			res.PeakMemMB = peak
		}
		if usec := readCgroupCPUUsec(unit); usec > 0 {
			avg := (float64(usec) / 1e6) / wallSec
			res.AvgCPUCores = float64(int(avg*10+0.5)) / 10.0
		}
	}
	if peakWatchCores > res.AvgCPUCores {
		res.PeakCPUCores = float64(int(peakWatchCores*10+0.5)) / 10.0
	} else {
		res.PeakCPUCores = res.AvgCPUCores
	}
	if memKilled {
		res.ExitCode = 137
		res.FailReason = fmt.Sprintf("killed: memory cap %s reached", formatMemCap(req.MemMB))
		if out != nil {
			fmt.Fprintln(out, "takt:", res.FailReason)
		}
		return res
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
		ws, hasWS := exitErr.Sys().(syscall.WaitStatus)
		sigKill := (hasWS && ws.Signaled() && ws.Signal() == syscall.SIGKILL) || res.ExitCode == 137 || res.ExitCode == -1
		if usedSystemd && req.MemMB > 0 && ctx.Err() == nil && (readCgroupOOMKills(unit) > 0 || (sigKill && (res.PeakMemMB == 0 || res.PeakMemMB >= req.MemMB*85/100))) {
			msg := fmt.Sprintf("killed: memory cap %s reached", formatMemCap(req.MemMB))
			res.ExitCode = 137
			res.FailReason = msg
			if out != nil {
				_, _ = fmt.Fprintf(out, "\ntakt: %s\n", msg)
			}
			return res
		}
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
	PauseContainers(jobID, true)
	cg := cgroupPath("takt-" + sanitizeUnit(jobID))
	if err := os.WriteFile(filepath.Join(cg, "cgroup.freeze"), []byte("1"), 0o644); err != nil {
		return err
	}
	_ = os.WriteFile(filepath.Join(cg, "memory.reclaim"), []byte("max"), 0o644)
	return nil
}

// Thaw resumes a frozen Linux cgroup job.
func Thaw(jobID string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	PauseContainers(jobID, false)
	cg := cgroupPath("takt-" + sanitizeUnit(jobID))
	return os.WriteFile(filepath.Join(cg, "cgroup.freeze"), []byte("0"), 0o644)
}

// Stop terminates a job's systemd scope on Linux.
func Stop(jobID string) error {
	clean := sanitizeUnit(jobID)
	defer StopContainers(jobID)
	if hasSystemdUser() {
		units := []string{"takt-" + clean + ".scope"}
		for att := 0; att <= 5; att++ {
			units = append(units,
				fmt.Sprintf("takt-%s-r%d.scope", clean, att),
				fmt.Sprintf("takt-runner-%s-r%d.service", clean, att),
			)
		}
		args := append([]string{"--user", "stop"}, units...)
		_ = exec.Command("systemctl", args...).Run()
	}
	// Also stop any detached runner process group recorded by pidfile (macOS / non-systemd).
	for att := 0; att <= 5; att++ {
		dir := JobRuntimeDir(jobID, att)
		if pid := readPIDFile(dir); pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			_ = syscall.Kill(pid, syscall.SIGTERM)
			time.Sleep(100 * time.Millisecond)
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return nil
}

func cgroupPath(unit string) string {
	uid := os.Getuid()
	nested := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/takt.slice/takt-jobs.slice/%s.scope", uid, uid, unit)
	if _, err := os.Stat(nested); err == nil {
		return nested
	}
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

func readCgroupOOMKills(unit string) int {
	data, err := os.ReadFile(filepath.Join(cgroupPath(unit), "memory.events"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && (fields[0] == "oom_kill" || fields[0] == "oom_group_kill") {
			if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func readCgroupCPUUsec(unit string) int64 {
	data, err := os.ReadFile(filepath.Join(cgroupPath(unit), "cpu.stat"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "usage_usec" {
			v, _ := strconv.ParseInt(fields[1], 10, 64)
			return v
		}
	}
	return 0
}

func processGroupStats(pgid int) (rssMB int, cpuCores float64) {
	out, err := exec.Command("ps", "-A", "-o", "pgid=,rss=,%cpu=").Output()
	if err != nil {
		return 0, 0
	}
	var kb int64
	var pct float64
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		g, err1 := strconv.Atoi(fields[0])
		r, err2 := strconv.ParseInt(fields[1], 10, 64)
		c, err3 := strconv.ParseFloat(fields[2], 64)
		if err1 == nil && err2 == nil && g == pgid {
			kb += r
			if err3 == nil {
				pct += c
			}
		}
	}
	return int(kb / 1024), pct / 100.0
}
