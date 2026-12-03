// Package agentscope reads the memory of coding agent sessions that run
// in their own systemd scope in takt-agents.slice (takt agent, takt
// protect --self), each capped by MemoryHigh and MemoryMax. A session at
// its cap is throttled by the kernel: every process in it, the agent
// included, stalls while the rest of the machine has memory to spare. Its
// stall still shows in the machine's own pressure figure, since on
// cgroup v2 a stalled task counts toward every cgroup above it.
//
// It reads cgroup v2 files only, from a root given to it, so it is silent
// (finds nothing) wherever there are none: macOS, Windows, cgroup v1.
package agentscope

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The slice and the scope names Takt runs sessions in.
const (
	Slice       = "takt-agents.slice"
	scopePrefix = "takt-agent-"
	scopeSuffix = ".scope"
)

// A session is at its cap when its memory is within NearCapFraction of its
// cap (memory.high, else memory.max) and its processes all waited for
// memory (PSI full avg10) at least StallFullPct of the last 10 seconds.
// Near its cap alone is a session whose cache fills its share, which the
// kernel reclaims without stalling anyone; stalled alone is a machine
// short of memory, not this session's cap.
const (
	NearCapFraction = 0.95
	StallFullPct    = 20.0
)

// Pressure is one session scope's memory.
type Pressure struct {
	Dir     string  // the scope's cgroup folder
	Scope   string  // takt-agent-claude-1234.scope
	Agent   string  // claude
	PID     int     // 1234: the process the scope was made for
	Current int64   // memory.current, bytes
	High    int64   // memory.high, bytes; 0 for none
	Max     int64   // memory.max, bytes; 0 for none
	Full    float64 // memory PSI full avg10
	Some    float64 // memory PSI some avg10
}

// Cap is the limit the kernel throttles the session at: memory.high when
// set, else memory.max; 0 when it has neither.
func (p Pressure) Cap() int64 {
	if p.High > 0 {
		return p.High
	}
	return p.Max
}

// AtCap says whether the session is stalled at its own cap.
func (p Pressure) AtCap() bool {
	c := p.Cap()
	return c > 0 && float64(p.Current) >= NearCapFraction*float64(c) && p.Full >= StallFullPct
}

// ParseScope splits a scope's name into its agent and pid; ok is false for
// a name that isn't a Takt agent scope.
func ParseScope(name string) (agent string, pid int, ok bool) {
	rest, found := strings.CutPrefix(name, scopePrefix)
	if !found {
		return "", 0, false
	}
	rest, found = strings.CutSuffix(rest, scopeSuffix)
	if !found {
		return "", 0, false
	}
	i := strings.LastIndexByte(rest, '-')
	if i <= 0 {
		return "", 0, false
	}
	pid, err := strconv.Atoi(rest[i+1:])
	if err != nil || pid <= 0 {
		return "", 0, false
	}
	return rest[:i], pid, true
}

// OwnScope is the session scope a process is in, from its /proc/<pid>/cgroup
// text (the cgroup v2 line), as a folder under root; ok is false outside one.
func OwnScope(root, procCgroup string) (string, bool) {
	for _, line := range strings.Split(procCgroup, "\n") {
		path, found := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !found {
			continue
		}
		parts := strings.Split(strings.Trim(path, "/"), "/")
		for i, part := range parts {
			if i > 0 && parts[i-1] == Slice {
				if _, _, ok := ParseScope(part); ok {
					return filepath.Join(append([]string{root}, parts[:i+1]...)...), true
				}
			}
		}
	}
	return "", false
}

// Read reads the session scope at dir; ok is false when its memory files
// can't be read.
func Read(dir string) (Pressure, bool) {
	p := Pressure{Dir: dir, Scope: filepath.Base(dir)}
	p.Agent, p.PID, _ = ParseScope(p.Scope)
	var ok bool
	if p.Current, ok = readBytes(filepath.Join(dir, "memory.current")); !ok {
		return p, false
	}
	p.High, _ = readBytes(filepath.Join(dir, "memory.high"))
	p.Max, _ = readBytes(filepath.Join(dir, "memory.max"))
	p.Some, p.Full, ok = readMemoryPSI(filepath.Join(dir, "memory.pressure"))
	return p, ok
}

// List reads every session scope under root: in each user's manager
// (user@<uid>.service/takt.slice/takt-agents.slice) and in a system
// takt.slice.
func List(root string) []Pressure {
	var dirs []string
	for _, pattern := range []string{
		filepath.Join(root, "user.slice", "user-*.slice", "user@*.service", "takt.slice", Slice, scopePrefix+"*"+scopeSuffix),
		filepath.Join(root, "takt.slice", Slice, scopePrefix+"*"+scopeSuffix),
	} {
		m, _ := filepath.Glob(pattern)
		dirs = append(dirs, m...)
	}
	var out []Pressure
	for _, d := range dirs {
		if p, ok := Read(d); ok {
			out = append(out, p)
		}
	}
	return out
}

// readBytes reads a memory.* value; "max" (no limit) reads as 0.
func readBytes(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(b))
	if s == "max" {
		return 0, true
	}
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil
}

// readMemoryPSI reads a memory.pressure file's some and full avg10.
func readMemoryPSI(path string) (some, full float64, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		for _, tok := range f[1:] {
			v, found := strings.CutPrefix(tok, "avg10=")
			if !found {
				continue
			}
			x, err := strconv.ParseFloat(v, 64)
			if err != nil {
				continue
			}
			switch f[0] {
			case "some":
				some, ok = x, true
			case "full":
				full = x
			}
		}
	}
	return some, full, ok
}

// Proc is one process of a session.
type Proc struct {
	PID     int
	RSS     int64 // bytes
	Command string
}

// maxProcs bounds how many processes Top reads.
const maxProcs = 4096

// Top lists the n processes in the cgroup at dir (and the cgroups under
// it) with the most resident memory, read from procRoot (/proc), leaving
// out those in skip (the agent itself: stopping it ends the session).
func Top(dir, procRoot string, n int, skip map[int]bool) []Proc {
	var pids []int
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || len(pids) >= maxProcs {
			return nil
		}
		f, err := os.Open(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			return nil
		}
		defer f.Close()
		s := bufio.NewScanner(f)
		for s.Scan() && len(pids) < maxProcs {
			if pid, err := strconv.Atoi(strings.TrimSpace(s.Text())); err == nil {
				pids = append(pids, pid)
			}
		}
		return nil
	})
	var procs []Proc
	for _, pid := range pids {
		if skip[pid] {
			continue
		}
		rss, ok := rssOf(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
		if !ok {
			continue
		}
		procs = append(procs, Proc{PID: pid, RSS: rss, Command: commandOf(procRoot, pid)})
	}
	sort.SliceStable(procs, func(i, j int) bool { return procs[i].RSS > procs[j].RSS })
	if len(procs) > n {
		procs = procs[:n]
	}
	return procs
}

func rssOf(status string) (int64, bool) {
	b, err := os.ReadFile(status)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, found := strings.CutPrefix(line, "VmRSS:"); found {
			f := strings.Fields(v)
			if len(f) == 0 {
				return 0, false
			}
			kb, err := strconv.ParseInt(f[0], 10, 64)
			return kb * 1024, err == nil
		}
	}
	return 0, false // a kernel thread, or a process that is exiting
}

// maxCommand is how much of a command line a process is named by.
const maxCommand = 60

func commandOf(procRoot string, pid int) string {
	b, _ := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	words := strings.Fields(strings.ReplaceAll(string(b), "\x00", " "))
	if len(words) == 0 {
		c, _ := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm"))
		return strings.TrimSpace(string(c))
	}
	words[0] = filepath.Base(words[0])
	s := strings.Join(words, " ")
	if len(s) > maxCommand {
		s = s[:maxCommand-3] + "..."
	}
	return s
}

// Size says a byte count the way the message does: 12G, 12.5G, 800M.
func Size(b int64) string {
	const g = 1 << 30
	if b >= g {
		v := float64(b) / g
		if v >= 100 || v == float64(int64(v)) {
			return fmt.Sprintf("%.0fG", v)
		}
		s := fmt.Sprintf("%.1fG", v)
		return strings.Replace(s, ".0G", "G", 1)
	}
	return fmt.Sprintf("%dM", b>>20)
}

// Warning is what an agent reads when its own session is at its cap: how
// far, the biggest processes in it, and what to do. "" otherwise.
func Warning(p Pressure, top []Proc) string {
	if !p.AtCap() {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Takt: this session is at its memory cap (%s of %s, %.0f%% stalled), so everything in it, you included, runs slowly while the machine has memory to spare.", Size(p.Current), Size(p.Cap()), p.Full)
	if len(top) > 0 {
		b.WriteString(" The biggest processes here are: ")
		for i, pr := range top {
			if i > 0 {
				b.WriteString("; ")
			}
			fmt.Fprintf(&b, "pid %d %s (%s)", pr.PID, pr.Command, Size(pr.RSS))
		}
		b.WriteString(".")
	}
	b.WriteString(" Move that work to `takt run` and stop them by their exact pid.")
	return b.String()
}

// OwnWarning is Warning for the session the calling process runs in, read
// from cgroupRoot and procRoot; "" outside a session scope, below its cap,
// or when anything can't be read.
func OwnWarning(cgroupRoot, procRoot string) string {
	b, err := os.ReadFile(filepath.Join(procRoot, "self", "cgroup"))
	if err != nil {
		return ""
	}
	dir, ok := OwnScope(cgroupRoot, string(b))
	if !ok {
		return ""
	}
	p, ok := Read(dir)
	if !ok || !p.AtCap() {
		return ""
	}
	skip := ancestors(procRoot)
	skip[p.PID] = true
	return Warning(p, Top(dir, procRoot, 3, skip))
}

// ancestors are the calling process and its parents, up to init: the
// hook, the shell that ran it, and the agent.
func ancestors(procRoot string) map[int]bool {
	out := map[int]bool{}
	self, err := os.Readlink(filepath.Join(procRoot, "self"))
	if err != nil {
		return out
	}
	pid, _ := strconv.Atoi(filepath.Base(self))
	for i := 0; pid > 1 && i < 64 && !out[pid]; i++ {
		out[pid] = true
		pid = parentOf(procRoot, pid)
	}
	return out
}

func parentOf(procRoot string, pid int) int {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	s := string(b)
	r := strings.LastIndexByte(s, ')')
	if r < 0 || r+2 >= len(s) {
		return 0
	}
	f := strings.Fields(s[r+2:])
	if len(f) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(f[1])
	return ppid
}
