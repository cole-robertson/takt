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
	"takt.now/takt/internal/protect"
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
		if l1, _, _, ok := sysctlLoadAvg(); ok {
			load1 = l1
		} else if out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output(); err == nil {
			s := strings.Trim(strings.TrimSpace(string(out)), "{}")
			fields := strings.Fields(s)
			if len(fields) >= 1 {
				load1, _ = strconv.ParseFloat(fields[0], 64)
			}
		}
		if rows, err := psSnapshot(); err == nil {
			var sum float64
			for _, r := range rows {
				sum += r.CPUPct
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
		if b, ok := sysctlMemSize(); ok {
			totalMB = int(b / (1024 * 1024))
		} else if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			b, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
			totalMB = int(b / (1024 * 1024))
		}
		if out, err := liveOutput("vm_stat"); err == nil {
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
			if out, err := liveOutput("memory_pressure"); err == nil {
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
	rows, err := psSnapshot()
	if err != nil {
		return 0
	}
	var kb int64
	for _, r := range rows {
		name := strings.ToLower(filepath.Base(r.Comm))
		for _, k := range protect.KnownAgentNames {
			if name == k || strings.HasPrefix(name, k+"-") {
				kb += r.RSSKB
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
		"kvm":   "test -w /dev/kvm",
		"xcode": "xcode-select -p >/dev/null 2>&1",
		// xcrun on a Mac without developer tools opens Apple's installer
		// dialog, so only ask it once xcode-select knows a developer directory.
		"ios-simulator": "xcode-select -p >/dev/null 2>&1 && xcrun simctl list devices >/dev/null 2>&1",
		"ruby":          "command -v ruby >/dev/null 2>&1 || test -x \"$HOME/.local/share/mise/shims/ruby\"",
		"go":            "command -v go >/dev/null 2>&1",
		"node":          "command -v node >/dev/null 2>&1 || test -x \"$HOME/.local/share/mise/shims/node\"",
	}
	if macOSVMsOn() && macVMReady() {
		feats = append(feats, "macos-vm") // macOS jobs run in fresh Tart VMs here
	}
	if macOSVMsOn() && macImagePulled(MacOSXcodeImage) {
		feats = append(feats, "macos-vm-xcode") // and jobs that need Xcode or a simulator
	}
	if windowsVMReady() {
		// Windows jobs run in fresh VMs here, from a project's own image when
		// its takt.yml declares one (this build's way of building it).
		feats = append(feats, "windows", "windows-vm", model.WindowsSetupFeature)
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

// scopeArgs are systemd-run's arguments to run req's command in a scope of
// its own in takt-jobs.slice: its CPU weight from its cores and priority,
// capped at its memory. The weight only ranks it against the other jobs;
// Interactive mode lowers takt-jobs.slice itself, live, so the person at the
// machine comes first and comes first no longer as soon as someone says so.
// A job started in Interactive mode also runs at nice 19 (a scope takes no
// Nice=, so under nice), as the worker renices running jobs when Interactive
// mode turns on.
func scopeArgs(req ExecRequest, unit string) []string {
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
	args = append(args, "--")
	if req.Interactive {
		args = append(args, "nice", "-n", "19")
	}
	return append(args, "sh", "-c", req.Command)
}

// Exec runs a command in place, in one systemd scope capped at req.MemMB:
// a --here job, or `takt run` while the coordinator is down. Only Linux
// with a systemd user session runs jobs this way; everywhere else jobs run
// in containers or VMs.
func Exec(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if !hasSystemdUser() {
		msg := "jobs run in place (--here) only on Linux with a systemd user session"
		if out != nil {
			fmt.Fprintln(out, "takt:", msg)
		}
		return ExecResult{ExitCode: 1, InfraError: msg}
	}
	if req.TimeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSec)*time.Second)
		defer cancel()
	}

	unit := fmt.Sprintf("takt-%s-r%d", sanitizeUnit(req.JobID), req.Attempt)
	prepareJobSlices(req.Interactive)
	if req.PrepareCmd != "" { // Takt sends none for --here; a job that has one runs it first
		if out != nil {
			fmt.Fprintf(out, "takt: preparing: %s\n", req.PrepareCmd)
		}
		req.Command = posixPrepared(req.PrepareCmd, req.Command)
	}
	cmd := exec.CommandContext(ctx, "systemd-run", scopeArgs(req, unit)...)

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
	// The runner's environment is the service manager's, which may lack the
	// user's own tool directories; a job here finds what the user's shell does.
	if home, err := os.UserHomeDir(); err == nil {
		var present []string
		for _, d := range []string{
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, ".nix-profile", "bin"),
			"/usr/local/bin",
			"/nix/var/nix/profiles/default/bin",
		} {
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
	var peakWatchMB int
	var peakWatchCores float64
	if err := cmd.Start(); err != nil {
		return ExecResult{ExitCode: 1, InfraError: err.Error()}
	}
	doneWatch := make(chan struct{})
	var watchWG sync.WaitGroup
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
				if ws := cgroupWorkingSetMB(cgroupPath(unit)); ws > peakWatchMB {
					peakWatchMB = ws
				}
				if usec := readCgroupCPUUsec(unit); usec > 0 {
					if prevUsec > 0 && usec > prevUsec {
						if dt := now.Sub(prevAt).Seconds(); dt > 0.1 {
							if cores := (float64(usec-prevUsec) / 1e6) / dt; cores > peakWatchCores {
								peakWatchCores = cores
							}
						}
					}
					prevUsec = usec
					prevAt = now
				}
			}
		}
	}()
	err := cmd.Wait()
	close(doneWatch)
	watchWG.Wait()

	wallSec := time.Since(startTime).Seconds()
	if wallSec < 0.05 {
		wallSec = 0.05
	}
	res := ExecResult{PeakMemMB: peakWatchMB}
	// memory.peak counts page cache a build fills its cap with; the sampled
	// working set is what the job needs. Fall back to it for short jobs.
	if peak := readCgroupPeakMB(unit); peakWatchMB == 0 && peak > res.PeakMemMB {
		res.PeakMemMB = peak
	}
	if usec := readCgroupCPUUsec(unit); usec > 0 {
		avg := (float64(usec) / 1e6) / wallSec
		res.AvgCPUCores = float64(int(avg*10+0.5)) / 10.0
	}
	if peakWatchCores > res.AvgCPUCores {
		res.PeakCPUCores = float64(int(peakWatchCores*10+0.5)) / 10.0
	} else {
		res.PeakCPUCores = res.AvgCPUCores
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
		if req.MemMB > 0 && ctx.Err() == nil && (readCgroupOOMKills(unit) > 0 || (sigKill && (res.PeakMemMB == 0 || res.PeakMemMB >= req.MemMB*85/100))) {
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

func cgroupPath(unit string) string {
	uid := os.Getuid()
	nested := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/takt.slice/takt-jobs.slice/%s.scope", uid, uid, unit)
	if _, err := os.Stat(nested); err == nil {
		return nested
	}
	return fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/takt-jobs.slice/%s.scope", uid, uid, unit)
}

// cgroupWorkingSetMB is a cgroup's memory minus its inactive file cache,
// the memory it can't give back (what docker stats reports as usage).
func cgroupWorkingSetMB(dir string) int {
	cur, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0
	}
	used, _ := strconv.ParseInt(strings.TrimSpace(string(cur)), 10, 64)
	if stat, err := os.ReadFile(filepath.Join(dir, "memory.stat")); err == nil {
		for _, line := range strings.Split(string(stat), "\n") {
			if v, ok := strings.CutPrefix(line, "inactive_file "); ok {
				n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
				if n < used {
					used -= n
				}
				break
			}
		}
	}
	return int(used / (1024 * 1024))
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
