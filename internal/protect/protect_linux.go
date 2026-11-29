//go:build linux

package protect

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func hasSystemdUser() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

func readMemTotalMB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.Atoi(fields[1])
				return kb / 1024
			}
		}
	}
	return 0
}

// EnsureSlices creates takt.slice, takt-agents.slice, and takt-jobs.slice
// idempotently under ~/.config/systemd/user and reloads systemd --user.
func EnsureSlices(memoryLow string) (Result, error) {
	res := Result{OS: "linux", Slice: "takt-agents.slice"}
	if !hasSystemdUser() {
		res.Message = "Linux without systemd user manager: admission headroom active, cgroup slices unavailable"
		return res, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return res, err
	}
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		return res, err
	}

	totalMB := readMemTotalMB()
	if strings.TrimSpace(memoryLow) == "" {
		memoryLow = DefaultMemoryLow(totalMB)
	}
	memoryMax := DefaultMemoryMax(totalMB)
	res.MemoryLow = memoryLow
	res.MemoryMax = memoryMax

	files := map[string]string{
		"takt.slice": fmt.Sprintf(`[Unit]
Description=Takt coding agent sessions and jobs

# Two children share this parent slice: takt-agents.slice (sessions) and
# takt-jobs.slice (builds, tests, browsers, renders). Under contention they
# yield to the desktop, and oomd watches the children so a job's memory
# pressure never kills an agent session.
[Slice]
CPUAccounting=true
MemoryAccounting=true
CPUWeight=20
IOWeight=20
MemoryLow=%s
MemoryMax=%s
MemorySwapMax=16G
`, memoryLow, memoryMax),
		"takt-agents.slice": fmt.Sprintf(`[Unit]
Description=Takt coding agent sessions (Claude Code, Codex, Antigravity, herdr)

# Protected first %s via MemoryLow and ManagedOOMPreference=avoid so the kernel
# and systemd-oomd reclaim from or kill takt-jobs.slice before touching sessions.
[Slice]
CPUAccounting=true
MemoryAccounting=true
CPUWeight=100
IOWeight=100
MemoryLow=%s
ManagedOOMPreference=avoid
ManagedOOMMemoryPressure=kill
ManagedOOMMemoryPressureLimit=90%%
ManagedOOMMemoryPressureDurationSec=60s
`, memoryLow, memoryLow),
		"takt-jobs.slice": `[Unit]
Description=Takt worker jobs (builds, tests, browsers, renders)

# Jobs are always reclaimed and OOM-killed before agent sessions.
[Slice]
CPUAccounting=true
MemoryAccounting=true
CPUWeight=50
IOWeight=50
ManagedOOMMemoryPressure=kill
ManagedOOMMemoryPressureLimit=60%
ManagedOOMMemoryPressureDurationSec=20s
`,
	}

	changed := false
	for name, content := range files {
		p := filepath.Join(unitDir, name)
		prev, err := os.ReadFile(p)
		if err != nil || string(prev) != content {
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				return res, err
			}
			res.SlicesWritten = append(res.SlicesWritten, name)
			changed = true
		}
	}

	if changed {
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	}
	_ = exec.Command("systemctl", "--user", "start", "takt.slice", "takt-agents.slice", "takt-jobs.slice").Run()

	res.Protected = true
	res.Message = fmt.Sprintf("systemd user slices active: takt-agents.slice (MemoryLow=%s, oomd avoid) and takt-jobs.slice (oomd kill) under takt.slice (MemoryMax=%s)", memoryLow, memoryMax)
	return res, nil
}

// ProtectSelf attaches the calling agent's process tree to its own scope in takt-agents.slice.
// Idempotent: a no-op if already inside takt-agents.slice.
func ProtectSelf(callerPID int, memoryLow string) (Result, error) {
	res, err := EnsureSlices(memoryLow)
	if err != nil {
		return res, err
	}
	if !hasSystemdUser() {
		return res, nil
	}

	if callerPID <= 0 {
		callerPID = os.Getppid()
	}
	agentPID, agentName := findAgentAncestor(callerPID)
	res.AgentPID = agentPID
	res.AgentName = agentName

	if cg := readCgroup(agentPID); strings.Contains(cg, "takt-agents.slice") {
		res.AlreadyProtected = true
		res.Protected = true
		res.Scope = extractScopeFromCgroup(cg)
		res.Message = fmt.Sprintf("already protected in takt-agents.slice (%s, pid %d)", res.Scope, agentPID)
		return res, nil
	}

	scopeName := fmt.Sprintf("takt-agent-%s-%d.scope", sanitizeUnitPart(agentName), agentPID)
	res.Scope = scopeName

	pids := collectProcessTree(agentPID)
	if len(pids) == 0 {
		pids = []int{agentPID}
	}

	if _, err := exec.LookPath("busctl"); err != nil {
		res.Protected = false
		res.Message = "busctl not found; restart session via `takt agent -- <cmd>` to isolate in takt-agents.slice"
		return res, fmt.Errorf("busctl not found: %w", err)
	}

	// Create transient scope in takt-agents.slice with the agent PID attached.
	args := []string{
		"--user", "call",
		"org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager",
		"StartTransientUnit", "ssa(sv)a(sa(sv))",
		scopeName, "fail",
		"3",
		"Slice", "s", "takt-agents.slice",
		"CollectMode", "s", "inactive-or-failed",
		"PIDs", "au", strconv.Itoa(len(pids)),
	}
	for _, p := range pids {
		args = append(args, strconv.Itoa(p))
	}
	args = append(args, "0")

	out, err := exec.Command("busctl", args...).CombinedOutput()
	if err != nil {
		// If scope already exists, attach PIDs via AttachProcessesToUnit.
		attachArgs := []string{
			"--user", "call",
			"org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager",
			"AttachProcessesToUnit", "ssau",
			scopeName, "", strconv.Itoa(len(pids)),
		}
		for _, p := range pids {
			attachArgs = append(attachArgs, strconv.Itoa(p))
		}
		if out2, err2 := exec.Command("busctl", attachArgs...).CombinedOutput(); err2 != nil {
			res.Protected = false
			return res, fmt.Errorf("attach pid %d to %s: %v (%s) / %v (%s)", agentPID, scopeName, err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
		}
	}

	res.Protected = true
	res.Message = fmt.Sprintf("protected %s (pid %d, %d process(es)) in takt-agents.slice/%s", agentName, agentPID, len(pids), scopeName)
	return res, nil
}

// RunAgent launches cmdArgs inside its own systemd scope in takt-agents.slice.
func RunAgent(name, memHigh, memMax string, cmdArgs []string) error {
	if len(cmdArgs) == 0 {
		return fmt.Errorf("missing command")
	}
	binPath, err := exec.LookPath(cmdArgs[0])
	if err != nil {
		return fmt.Errorf("%s: command not found", cmdArgs[0])
	}
	if name == "" {
		name = filepath.Base(cmdArgs[0])
	}

	if hasSystemdUser() {
		_, _ = EnsureSlices("")
		if srPath, err := exec.LookPath("systemd-run"); err == nil {
			unit := fmt.Sprintf("takt-agent-%s-%d", sanitizeUnitPart(name), os.Getpid())
			srArgs := []string{
				"systemd-run", "--user", "--scope", "--quiet", "--collect",
				"--slice=takt-agents.slice",
				"--unit=" + unit,
				"--description=Takt agent: " + strings.Join(cmdArgs, " "),
			}
			if memHigh != "" {
				srArgs = append(srArgs, "-p", "MemoryHigh="+memHigh)
			}
			if memMax != "" {
				srArgs = append(srArgs, "-p", "MemoryMax="+memMax)
			}
			srArgs = append(srArgs, "--", binPath)
			srArgs = append(srArgs, cmdArgs[1:]...)
			return syscall.Exec(srPath, srArgs, os.Environ())
		}
	}

	execArgs := append([]string{cmdArgs[0]}, cmdArgs[1:]...)
	return syscall.Exec(binPath, execArgs, os.Environ())
}

func readProcStat(pid int) (comm string, ppid int, ok bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false
	}
	s := string(data)
	l := strings.IndexByte(s, '(')
	r := strings.LastIndexByte(s, ')')
	if l < 0 || r <= l || r+2 >= len(s) {
		return "", 0, false
	}
	comm = s[l+1 : r]
	fields := strings.Fields(s[r+2:])
	if len(fields) < 2 {
		return comm, 0, false
	}
	ppid, _ = strconv.Atoi(fields[1])
	return comm, ppid, true
}

func readCgroup(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func extractScopeFromCgroup(cg string) string {
	for _, part := range strings.Split(cg, "/") {
		if strings.HasSuffix(part, ".scope") {
			return strings.TrimSpace(part)
		}
	}
	return "takt-agents.slice"
}

func findAgentAncestor(startPID int) (int, string) {
	cur := startPID
	fallbackPID := startPID
	fallbackName := "session"
	if c, _, ok := readProcStat(startPID); ok && c != "" {
		fallbackName = c
	}
	bestPID, bestName := 0, ""
	for depth := 0; depth < 10 && cur > 1; depth++ {
		comm, ppid, ok := readProcStat(cur)
		if !ok {
			break
		}
		if isKnownAgent(comm) {
			bestPID = cur
			bestName = comm
			// Stop at the agent itself rather than climbing into herdr/terminal.
			if strings.ToLower(comm) != "herdr" {
				return bestPID, bestName
			}
		}
		cur = ppid
	}
	if bestPID > 0 {
		return bestPID, bestName
	}
	return fallbackPID, fallbackName
}

func collectProcessTree(rootPID int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []int{rootPID}
	}
	children := map[int][]int{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		_, ppid, ok := readProcStat(pid)
		if ok && ppid > 0 {
			children[ppid] = append(children[ppid], pid)
		}
	}
	var out []int
	queue := []int{rootPID}
	seen := map[int]bool{rootPID: true}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		out = append(out, p)
		for _, ch := range children[p] {
			if !seen[ch] {
				seen[ch] = true
				queue = append(queue, ch)
			}
		}
	}
	return out
}
