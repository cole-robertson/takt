//go:build linux

package protect

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"takt.now/takt/internal/systemdrun"
)

// HasSystemdUser says whether this machine runs systemd, whose user
// manager runs Takt's services and slices.
func HasSystemdUser() bool { return hasSystemdUser() }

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
// idempotently in the user's systemd unit directory and starts them, so a
// bare machine needs nothing set up by hand. It says in Notes what the
// machine can't apply (controllers not delegated, no systemd-oomd) and how
// to fix it; jobs run either way.
func EnsureSlices() (Result, error) {
	res := Result{OS: "linux", Slice: "takt-agents.slice"}
	if !hasSystemdUser() {
		res.Message = "Linux without systemd user manager: admission headroom active, cgroup slices unavailable"
		return res, nil
	}

	unitDir, err := userUnitDir()
	if err != nil {
		return res, err
	}

	totalMB := readMemTotalMB()
	memoryLow := DefaultMemoryLow(totalMB)
	memoryMax := DefaultMemoryMax(totalMB)
	res.MemoryLow = memoryLow
	res.MemoryMax = memoryMax

	res.SlicesWritten, err = writeSlices(unitDir, memoryLow, memoryMax)
	if err != nil {
		return res, err
	}
	changed := len(res.SlicesWritten) > 0

	if changed {
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	}
	_ = exec.Command("systemctl", "--user", "start", "takt.slice", "takt-agents.slice", "takt-jobs.slice").Run()

	res.Protected = true
	res.Message = fmt.Sprintf("systemd user slices active: takt-agents.slice (MemoryLow=%s, oomd avoid) and takt-jobs.slice (oomd kill) under takt.slice (MemoryMax=%s)", memoryLow, memoryMax)
	controllers, known := userControllers()
	res.Notes = supportNotes(controllers, known, oomdActive(), osRelease())
	for _, n := range res.Notes {
		res.Message += "\nnote: " + n
	}
	return res, nil
}

// userUnitDir is where systemd looks for this user's own units.
func userUnitDir() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "systemd", "user"), nil
}

const systemdOOMDurationMin = 256

var (
	systemdVerOnce      sync.Once
	systemdVerMajor     int
	systemdMajorVersion = detectSystemdMajor
)

// parseSystemdMajor extracts the major release number from `systemctl --version`
// output (e.g. "systemd 255 (255.4-1ubuntu8.4)" -> 255), or 0 when unparseable.
func parseSystemdMajor(out string) int {
	first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	fields := strings.Fields(first)
	if len(fields) < 2 || fields[0] != "systemd" {
		return 0
	}
	v, err := strconv.Atoi(fields[1])
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func detectSystemdMajor() int {
	if testing.Testing() {
		return 0
	}
	systemdVerOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "systemctl", "--version").CombinedOutput()
		if err != nil {
			return
		}
		systemdVerMajor = parseSystemdMajor(string(out))
	})
	return systemdVerMajor
}

// sliceUnits are the three slices: takt.slice, and under it (by systemd's
// dash naming) takt-agents.slice and takt-jobs.slice.
func sliceUnits(memoryLow, memoryMax string) map[string]string {
	oomDuration := "ManagedOOMMemoryPressureDurationSec=20s\n"
	if v := systemdMajorVersion(); v > 0 && v < systemdOOMDurationMin {
		oomDuration = ""
	}
	return map[string]string{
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
Description=Takt coding agent sessions (Claude Code, Codex, Antigravity and others)

# Protected first %s via MemoryLow and ManagedOOMPreference=avoid so the kernel
# and systemd-oomd reclaim from or kill jobs before touching sessions. No
# pressure rule of its own: with one, a machine short of memory because of its
# jobs had oomd kill the biggest agent session here instead of a job.
[Slice]
CPUAccounting=true
MemoryAccounting=true
CPUWeight=100
IOWeight=100
MemoryLow=%s
ManagedOOMPreference=avoid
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
` + oomDuration,
	}
}

// writeSlices writes the slices into dir, creating it, and returns the ones
// that changed; unchanged files are left alone.
func writeSlices(dir, memoryLow, memoryMax string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var written []string
	files := sliceUnits(memoryLow, memoryMax)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := filepath.Join(dir, name)
		if prev, err := os.ReadFile(p); err == nil && string(prev) == files[name] {
			continue
		}
		if err := os.WriteFile(p, []byte(files[name]), 0o644); err != nil {
			return written, err
		}
		written = append(written, name)
	}
	return written, nil
}

// userControllers lists the cgroup controllers delegated to this user's
// systemd manager; known is false when the machine doesn't say (cgroup v1,
// or no user manager).
func userControllers() (string, bool) {
	uid := os.Getuid()
	data, err := os.ReadFile(fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/cgroup.controllers", uid, uid))
	if err != nil {
		return "", false
	}
	return string(data), true
}

func oomdActive() bool {
	return exec.Command("systemctl", "is-active", "--quiet", "systemd-oomd.service").Run() == nil
}

func osRelease() string {
	data, _ := os.ReadFile("/etc/os-release")
	return string(data)
}

// supportNotes says which parts of the slices' protection this machine
// doesn't apply, each with its fix. Distributions differ: Fedora runs
// systemd-oomd out of the box, Ubuntu only on its desktop (Ubuntu Server
// and cloud images don't), Arch ships it off, Debian packages it
// separately; older systemd delegates only some controllers to users.
func supportNotes(controllers string, known, oomd bool, release string) []string {
	var notes []string
	if known {
		have := map[string]bool{}
		for _, c := range strings.Fields(controllers) {
			have[c] = true
		}
		var missing []string
		for _, c := range []string{"memory", "cpu", "io"} {
			if !have[c] {
				missing = append(missing, c)
			}
		}
		if len(missing) > 0 {
			notes = append(notes, fmt.Sprintf("the %s cgroup controller(s) aren't delegated to your user, so the slices' %s settings do nothing; delegate them with: sudo mkdir -p /etc/systemd/system/user@.service.d && printf '[Service]\\nDelegate=cpu cpuset io memory pids\\n' | sudo tee /etc/systemd/system/user@.service.d/delegate.conf && sudo systemctl daemon-reload, then log in again",
				strings.Join(missing, ", "), weightsFor(missing)))
		}
	} else {
		notes = append(notes, "this machine doesn't use the unified cgroup hierarchy (cgroup v2) for your user, so the slices' memory guarantees may not apply")
	}
	if !oomd {
		notes = append(notes, "systemd-oomd isn't running, so jobs under memory pressure aren't stopped before sessions (MemoryLow still shields sessions); start it with: "+oomdFix(release))
	}
	return notes
}

func weightsFor(missing []string) string {
	var s []string
	for _, c := range missing {
		switch c {
		case "memory":
			s = append(s, "MemoryLow/MemoryMax")
		case "cpu":
			s = append(s, "CPUWeight")
		case "io":
			s = append(s, "IOWeight")
		}
	}
	return strings.Join(s, ", ")
}

// oomdFix is the command that starts systemd-oomd on this distribution, or
// each family's when it can't tell.
func oomdFix(release string) string {
	const (
		arch   = "sudo systemctl enable --now systemd-oomd"
		fedora = "sudo dnf install systemd-oomd-defaults && sudo systemctl enable --now systemd-oomd"
		debian = "sudo apt install systemd-oomd && sudo systemctl enable --now systemd-oomd"
	)
	id := ""
	for _, line := range strings.Split(release, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && (k == "ID" || k == "ID_LIKE") {
			id += " " + strings.Trim(v, `"'`)
		}
	}
	switch {
	case strings.Contains(id, "fedora") || strings.Contains(id, "rhel"):
		return fedora
	case strings.Contains(id, "debian") || strings.Contains(id, "ubuntu"):
		return debian
	case strings.Contains(id, "arch"):
		return arch
	}
	return "Arch: " + arch + "; Fedora: " + fedora + "; Debian/Ubuntu: " + debian
}

// ProtectSelf attaches the calling agent's process tree to its own scope in takt-agents.slice.
// Idempotent: a no-op if already inside takt-agents.slice.
func ProtectSelf(callerPID int) (Result, error) {
	res, err := EnsureSlices()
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
		_, _ = EnsureSlices()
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
			// The agent gets its arguments as written, "$" and all.
			flags, words := systemdrun.Scope(append([]string{binPath}, cmdArgs[1:]...))
			srArgs = append(append(append(srArgs, flags...), "--"), words...)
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
	for depth := 0; depth < 10 && cur > 1; depth++ {
		comm, ppid, ok := readProcStat(cur)
		if !ok {
			break
		}
		// Stop at the agent itself rather than climbing into its terminal.
		if isKnownAgent(comm) {
			return cur, comm
		}
		cur = ppid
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
