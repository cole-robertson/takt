package agentscope

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const gib = int64(1) << 30

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// scope writes a session scope's memory files under root.
func scope(t *testing.T, root, name string, current, high, max int64, some, full float64, pids ...int) string {
	t.Helper()
	dir := filepath.Join(root, "user.slice", "user-1000.slice", "user@1000.service", "takt.slice", Slice, name)
	limit := func(v int64) string {
		if v == 0 {
			return "max\n"
		}
		return strconv.FormatInt(v, 10) + "\n"
	}
	write(t, filepath.Join(dir, "memory.current"), strconv.FormatInt(current, 10)+"\n")
	write(t, filepath.Join(dir, "memory.high"), limit(high))
	write(t, filepath.Join(dir, "memory.max"), limit(max))
	write(t, filepath.Join(dir, "memory.pressure"), "some avg10="+strconv.FormatFloat(some, 'f', 2, 64)+" avg60=1.00 avg300=0.50 total=1\nfull avg10="+strconv.FormatFloat(full, 'f', 2, 64)+" avg60=1.00 avg300=0.50 total=1\n")
	var procs []string
	for _, p := range pids {
		procs = append(procs, strconv.Itoa(p))
	}
	write(t, filepath.Join(dir, "cgroup.procs"), strings.Join(procs, "\n")+"\n")
	return dir
}

func proc(t *testing.T, root string, pid, ppid int, rssKB int64, cmdline ...string) {
	t.Helper()
	d := filepath.Join(root, strconv.Itoa(pid))
	write(t, filepath.Join(d, "status"), "Name:\tx\nVmRSS:\t"+strconv.FormatInt(rssKB, 10)+" kB\n")
	write(t, filepath.Join(d, "cmdline"), strings.Join(cmdline, "\x00")+"\x00")
	write(t, filepath.Join(d, "stat"), strconv.Itoa(pid)+" (x y) S "+strconv.Itoa(ppid)+" 1 1\n")
}

func TestAtCap(t *testing.T) {
	cases := []struct {
		name               string
		current, high, max int64
		full               float64
		want               bool
	}{
		{"the incident: at its 12G high, 98% stalled", 12*gib + gib/2, 12 * gib, 16 * gib, 98, true},
		{"near its cap, not stalled: cache filling its share", 12 * gib, 12 * gib, 16 * gib, 0, false},
		{"stalled, far below its cap: the machine is short", 3 * gib, 12 * gib, 16 * gib, 60, false},
		{"just under the threshold", 12 * gib, 12 * gib, 0, StallFullPct - 0.1, false},
		{"at the threshold", 12*gib*19/20 + 1, 12 * gib, 0, StallFullPct, true},
		{"memory.max only", 16 * gib, 0, 16 * gib, 50, true},
		{"no cap", 40 * gib, 0, 0, 90, false},
	}
	for _, c := range cases {
		p := Pressure{Current: c.current, High: c.high, Max: c.max, Full: c.full}
		if got := p.AtCap(); got != c.want {
			t.Errorf("%s: AtCap %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParseScope(t *testing.T) {
	for name, want := range map[string]string{
		"takt-agent-claude-27195.scope":   "claude 27195",
		"takt-agent-claude-code-12.scope": "claude-code 12",
		"takt-agent-codex-9.scope":        "codex 9",
		"takt-agent-claude.scope":         "",
		"takt-agent-claude-x.scope":       "",
		"run-u12.scope":                   "",
		"takt-agent-claude-27195.service": "",
	} {
		agent, pid, ok := ParseScope(name)
		got := ""
		if ok {
			got = agent + " " + strconv.Itoa(pid)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestOwnScope(t *testing.T) {
	root := "/sys/fs/cgroup"
	got, ok := OwnScope(root, "0::/user.slice/user-1000.slice/user@1000.service/takt.slice/takt-agents.slice/takt-agent-claude-27195.scope\n")
	if !ok || got != root+"/user.slice/user-1000.slice/user@1000.service/takt.slice/takt-agents.slice/takt-agent-claude-27195.scope" {
		t.Errorf("%q %v", got, ok)
	}
	for _, cg := range []string{
		"0::/user.slice/user-1000.slice/session-2.scope\n",
		"0::/user.slice/user-1000.slice/user@1000.service/takt.slice/takt-jobs.slice/takt-job-1.scope\n",
		"12:memory:/user.slice\n",
		"",
	} {
		if _, ok := OwnScope(root, cg); ok {
			t.Errorf("%q: found a session scope", cg)
		}
	}
}

func TestOwnWarningNamesTheBiggestProcesses(t *testing.T) {
	cg, procRoot := t.TempDir(), t.TempDir()
	// The agent (27195) runs the hook through a shell (500 → 501); a test
	// suite's workers take the memory.
	dir := scope(t, cg, "takt-agent-claude-27195.scope", 12*gib+gib/2, 12*gib, 16*gib, 99, 98.2, 27195, 500, 501, 600, 601, 602, 603)
	proc(t, procRoot, 27195, 1, 2_000_000, "/usr/bin/claude")
	proc(t, procRoot, 500, 27195, 4_000, "/bin/bash", "-c", "takt hook pre-tool")
	proc(t, procRoot, 501, 500, 9_000, "/usr/bin/takt", "hook", "pre-tool")
	proc(t, procRoot, 600, 27195, 3_300_000, "/usr/bin/ruby", "bin/minitest-queue", "test/models/user_test.rb", "test/models/account_test.rb", "test/system/upload_test.rb")
	proc(t, procRoot, 601, 600, 2_900_000, "ruby", "test-queue worker 1")
	proc(t, procRoot, 602, 600, 2_800_000, "ruby", "test-queue worker 2")
	proc(t, procRoot, 603, 600, 100_000, "ruby", "test-queue worker 3")
	if err := os.Symlink("501", filepath.Join(procRoot, "self")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(procRoot, "501", "cgroup"), "0::"+strings.TrimPrefix(dir, cg)+"\n")

	got := OwnWarning(cg, procRoot)
	want := "Takt: this session is at its memory cap (12.5G of 12G, 98% stalled), so everything in it, you included, runs slowly while the machine has memory to spare. The biggest processes here are: pid 600 ruby bin/minitest-queue test/models/user_test.rb test/mod... (3.1G); pid 601 ruby test-queue worker 1 (2.8G); pid 602 ruby test-queue worker 2 (2.7G). Move that work to `takt run` and stop them by their exact pid."
	if got != want {
		t.Errorf("warning:\n got %s\nwant %s", got, want)
	}

	// Below its cap, or not stalled: nothing.
	scope(t, cg, "takt-agent-claude-27195.scope", 12*gib+gib/2, 12*gib, 16*gib, 10, 5, 27195)
	if got := OwnWarning(cg, procRoot); got != "" {
		t.Errorf("not stalled: %s", got)
	}
	// Outside a session scope, or with nothing to read: nothing.
	write(t, filepath.Join(procRoot, "501", "cgroup"), "0::/user.slice/user-1000.slice/session-2.scope\n")
	if got := OwnWarning(cg, procRoot); got != "" {
		t.Errorf("outside a scope: %s", got)
	}
	if got := OwnWarning(filepath.Join(cg, "missing"), filepath.Join(procRoot, "missing")); got != "" {
		t.Errorf("nothing to read: %s", got)
	}
}

func TestList(t *testing.T) {
	cg := t.TempDir()
	scope(t, cg, "takt-agent-claude-1.scope", 12*gib, 12*gib, 16*gib, 99, 98)
	scope(t, cg, "takt-agent-codex-2.scope", gib, 12*gib, 16*gib, 0, 0)
	write(t, filepath.Join(cg, "user.slice", "user-1000.slice", "user@1000.service", "takt.slice", Slice, "takt-agent-broken-3.scope", "memory.high"), "max\n")
	got := List(cg)
	if len(got) != 2 || got[0].Agent != "claude" || !got[0].AtCap() || got[1].Agent != "codex" || got[1].AtCap() {
		t.Fatalf("%+v", got)
	}
}

func TestSize(t *testing.T) {
	for b, want := range map[int64]string{12 * gib: "12G", 12*gib + gib/2: "12.5G", 800 << 20: "800M", 125 * gib: "125G"} {
		if got := Size(b); got != want {
			t.Errorf("%d: %s, want %s", b, got, want)
		}
	}
}
