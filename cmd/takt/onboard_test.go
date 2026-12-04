package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func collect() (func(string, ...any), *strings.Builder) {
	var b strings.Builder
	return func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }, &b
}

// Before sudo, the installer lists exactly what it sets up, one thing a
// line, as the report's sample has it.
func TestSetupPlanBeforeSudo(t *testing.T) {
	say, out := collect()
	setupPlan{goos: "linux", system: true, role: roleNew, person: "ann", agents: []string{"Claude Code", "Codex"}}.print(say, false)
	want := `Takt will set up this machine for everyone, from boot:
  · an account called takt, which runs Takt and its jobs
  · two services, takt (the coordinator) and takt-worker, started at boot
  · limits that keep jobs from taking your sessions' memory
  · you (ann) in the group takt, so your agents reach Takt and --here jobs run as you
  · Takt's skill and MCP server for Claude Code and Codex, and its hook where they run one
sudo asks for your password once.
`
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestSetupPlanOtherMachines(t *testing.T) {
	cases := []struct {
		p        setupPlan
		would    bool
		has, not []string
	}{
		{setupPlan{goos: "linux", system: true, role: roleJoin}, true,
			[]string{"Takt would set up", "one service, takt-worker, started at boot", "sudo asks"}, []string{"coordinator", "skill"}},
		{setupPlan{goos: "linux", system: true}, false,
			[]string{"the service takt-worker, started at boot, and takt (the coordinator) if this machine starts a fleet"}, []string{"firewall", "TCP port"}},
		// A coordinator opens its port in the firewall that is on, and says
		// so before sudo; a worker opens nothing.
		{setupPlan{goos: "linux", system: true, role: roleNew, firewall: "firewalld"}, false,
			[]string{"TCP port 7743 opened in firewalld, so your other machines reach the coordinator"}, nil},
		{setupPlan{goos: "linux", system: true, firewall: "ufw"}, false,
			[]string{"TCP port 7743 opened in ufw if this machine starts a fleet"}, nil},
		{setupPlan{goos: "linux", system: true, role: roleJoin, firewall: "ufw"}, false,
			nil, []string{"TCP port"}},
		{setupPlan{goos: "darwin", role: roleJoin, agents: []string{"Codex"}, clt: true}, false,
			[]string{"for you, from your login", "one LaunchAgent, now.takt.worker, running from your login", "Command Line Tools", "sudo asks"}, []string{"account", "limits"}},
		{setupPlan{goos: "darwin", role: roleJoin}, false,
			nil, []string{"sudo"}},
		{setupPlan{goos: "darwin", system: true, role: roleNew, person: "ann"}, false,
			[]string{"two LaunchDaemons, now.takt.coordinator and now.takt.worker, started at boot", "you (ann) in the group takt"}, nil},
		{setupPlan{goos: "windows", system: true, role: roleNew, person: `PC\ann`}, false,
			[]string{"two Windows services, takt-coordinator (the coordinator) and takt-worker", "User Account Control"}, []string{"sudo", "group takt", "Git"}},
		{setupPlan{goos: "windows", system: true, role: roleJoin, git: "winget"}, false,
			[]string{"Git for Windows (jobs get their code with it)"}, []string{"git-scm.com"}},
		// Everything the administrator step does is in the plan, the
		// restart and the firewall rule (private networks only) too, and
		// what Windows may ask.
		{setupPlan{goos: "windows", system: true, git: "winget", firewall: "Windows Firewall",
			windows:        []string{"Git for Windows (jobs get their code with it)", "QEMU (it runs Windows jobs' VMs)", "WSL 2 and the Virtual Machine Platform feature (container jobs run in a Linux VM of Takt's own in it)", "wake-on-LAN settings (Takt can put this machine to sleep when idle and wake it for work)"},
			windowsRestart: true}, false,
			[]string{"· QEMU (it runs Windows jobs' VMs)\n", "· WSL 2 and the Virtual Machine Platform", "· wake-on-LAN settings", "· then a restart of Windows", "TCP port 7743 and UDP 5353 (mDNS) opened in Windows Firewall if this machine starts a fleet, so your other machines find and reach its coordinator, on private networks only"},
			// Services listen as Takt's account: Windows Firewall asks
			// nobody about them.
			[]string{"If Windows Firewall asks"}},
		// What setup can't do is in the plan too (seen: QEMU was missing
		// from it, then the administrator step tried it).
		{setupPlan{goos: "windows", system: true, role: roleNew, firewall: "Windows Firewall",
			windowsSkip: []string{"QEMU (it runs Windows jobs' VMs): no winget or Scoop here; install QEMU for Windows from https://qemu.weilnetz.de/w64/"}}, false,
			[]string{"Setup leaves out QEMU (it runs Windows jobs' VMs): no winget or Scoop here; install QEMU for Windows from https://qemu.weilnetz.de/w64/\n"}, nil},
		{setupPlan{goos: "windows", system: true, role: roleJoin, git: "manual"}, false,
			[]string{"winget isn't available yet: install Git for Windows from https://git-scm.com, then run takt doctor"}, []string{"winget install"}},
		// The power setup is said before the password, for a worker only:
		// the coordinator's machine never sleeps.
		{setupPlan{goos: "linux", system: true, role: roleJoin, power: "let this machine be woken over the network and put to sleep when idle"}, false,
			[]string{"· let this machine be woken over the network and put to sleep when idle\n"}, nil},
		{setupPlan{goos: "linux", system: true, power: "let this machine be woken over the network and put to sleep when idle"}, false,
			[]string{"put to sleep when idle, if this machine joins a fleet"}, nil},
		{setupPlan{goos: "linux", system: true, role: roleNew, power: "let this machine be woken over the network and put to sleep when idle"}, false,
			nil, []string{"woken over the network"}},
	}
	for i, c := range cases {
		say, out := collect()
		c.p.print(say, c.would)
		for _, h := range c.has {
			if !strings.Contains(out.String(), h) {
				t.Errorf("%d: lacks %q:\n%s", i, h, out)
			}
		}
		for _, n := range c.not {
			if strings.Contains(out.String(), n) {
				t.Errorf("%d: has %q:\n%s", i, n, out)
			}
		}
	}
}

// The summary ends with numbered next steps: a new agent session, Codex's
// trust when it still waits for it, and another machine for a new fleet.
func TestNextSteps(t *testing.T) {
	got := nextSteps([]string{"Claude Code", "Codex"}, true, true, false)
	want := []string{
		"Start a new Claude Code or Codex session. Open ones don't know about Takt yet.",
		`In Codex, open /hooks and trust "takt hook pre-tool".`,
		"Add a machine: run this installer there, or from here: takt join <host>.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q", got)
	}
	got = nextSteps(nil, false, false, true)
	if len(got) != 2 || !strings.Contains(got[0], "takt run -- echo hello") || !strings.Contains(got[1], "takt skill install") {
		t.Errorf("a joined machine whose first job didn't run, with no agents: %q", got)
	}
}

func TestAgentNamesAndLists(t *testing.T) {
	if got := agentNames("Claude Code (skill + MCP + hook), Codex (skill + MCP), Cursor (skill)"); strings.Join(got, "|") != "Claude Code|Codex|Cursor" {
		t.Errorf("got %q", got)
	}
	if got := agentNames("none found here (takt skill install adds the skill later)"); len(got) != 0 {
		t.Errorf("no agents found, yet named %q", got)
	}
	if got := orList([]string{"A", "B", "C"}); got != "A, B or C" {
		t.Errorf("orList: %q", got)
	}
	if got := wrapLines("Start a new Claude Code or Codex session. Open ones don't know about Takt yet.", 56); len(got) != 2 || len(got[0]) > 56 {
		t.Errorf("wrap: %q", got)
	}
}

func fakeEnv(ms []model.Machine, run func(context.Context) (string, error)) firstJobEnv {
	return firstJobEnv{
		machines: func(context.Context) ([]model.Machine, error) { return ms, nil },
		run:      run,
		online:   50 * time.Millisecond,
		timeout:  time.Second,
		logHint:  "journalctl -u takt-worker",
		blocked:  func() string { return "" },
	}
}

func TestFirstJob(t *testing.T) {
	online := []model.Machine{{Name: "box", Online: true}}
	ok := func(context.Context) (string, error) {
		return "takt: 20261203-101500-0123abcd queued\nhello\ntakt: 20261203-101500-0123abcd done on box in 0.4s (exit 0)\n", nil
	}

	r := checkFirstJob(context.Background(), fakeEnv(online, ok), "box")
	say, out := collect()
	r.say(say)
	if !r.ok() || !strings.HasPrefix(out.String(), "First job ran here in ") || !strings.HasSuffix(out.String(), "s.\n") {
		t.Errorf("a job that ran: %+v %q", r, out)
	}

	// The worker never connects: the cause, and where its log is.
	r = checkFirstJob(context.Background(), fakeEnv(nil, ok), "box")
	if r.ok() || !strings.Contains(r.cause, "hasn't connected") || !strings.Contains(r.fix, "journalctl -u takt-worker") {
		t.Errorf("offline: %+v", r)
	}
	env := fakeEnv(nil, ok)
	env.blocked = func() string { return "allow takt in System Settings" }
	if r = checkFirstJob(context.Background(), env, "box"); !strings.Contains(r.fix, "System Settings") {
		t.Errorf("blocked: %+v", r)
	}

	// Not used for jobs: no job, and what turns it on.
	paused := []model.Machine{{Name: "box", Online: true, PausedSince: time.Now()}}
	if r = checkFirstJob(context.Background(), fakeEnv(paused, ok), "box"); r.skipped == "" || !strings.Contains(r.skipped, "--jobs on") {
		t.Errorf("paused: %+v", r)
	}

	// It runs, and says what container jobs still wait for.
	docker := []model.Machine{{Name: "box", Online: true, Readiness: []model.ReadyItem{
		{What: "Docker", Detail: "not usable by takt", Fix: "sudo usermod -aG docker takt && sudo systemctl restart takt-worker", Blocking: true},
		{What: "a note", Detail: "nothing waits", Info: true},
	}}}
	r = checkFirstJob(context.Background(), fakeEnv(docker, ok), "box")
	if !r.ok() || len(r.waiting) != 1 || !strings.Contains(r.waiting[0], "Some jobs wait here for Docker (not usable by takt). To fix it: sudo usermod") {
		t.Errorf("readiness: %+v", r)
	}

	// git, which the wizard installed a moment ago (a Mac's Command Line
	// Tools), while the worker's last report still lacks it: no "wait for
	// git" right after "the Command Line Tools are in".
	stale := []model.Machine{{Name: "box", Online: true, Readiness: []model.ReadyItem{
		{What: model.GitReadyWhat, Detail: "isn't installed; jobs get their code with it", Fix: "xcode-select --install", Blocking: true},
	}}}
	env = fakeEnv(stale, ok)
	env.gitHere = func() bool { return true }
	if r = checkFirstJob(context.Background(), env, "box"); len(r.waiting) != 0 {
		t.Errorf("git installed since the worker's report: %q", r.waiting)
	}
	env.gitHere = func() bool { return false }
	if r = checkFirstJob(context.Background(), env, "box"); len(r.waiting) != 1 || !strings.HasPrefix(r.waiting[0], "Some jobs wait here for git (isn't installed;") {
		t.Errorf("no git: %q", r.waiting)
	}

	// It fails: the last thing takt said is the cause.
	failed := func(context.Context) (string, error) {
		return "takt: 20261203-101500-0123abcd queued\ntakt: box can't run --here jobs as ann.\n", errors.New("exit status 1")
	}
	if r = checkFirstJob(context.Background(), fakeEnv(online, failed), "box"); r.cause != "box can't run --here jobs as ann" || r.fix == "" {
		t.Errorf("failed: %+v", r)
	}

	// The CLI ran it outside the fleet: that's no proof.
	outside := func(context.Context) (string, error) {
		return "takt: the coordinator on this machine doesn't answer, so this job runs here, under a 2 GB memory cap.\nhello\n", nil
	}
	if r = checkFirstJob(context.Background(), fakeEnv(online, outside), "box"); r.ok() || !strings.Contains(r.cause, "coordinator") {
		t.Errorf("outside the fleet: %+v", r)
	}

	// It hangs: the installer cancels the job it stops waiting for.
	var cancelled string
	env = fakeEnv(online, func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "takt: 20261203-101500-0123abcd queued\n", ctx.Err()
	})
	env.timeout = 20 * time.Millisecond
	env.cancel = func(_ context.Context, id string) { cancelled = id }
	if r = checkFirstJob(context.Background(), env, "box"); r.ok() || cancelled != "20261203-101500-0123abcd" {
		t.Errorf("timeout: %+v, cancelled %q", r, cancelled)
	}
}

// install.sh --dry-run installs nothing: it runs the downloaded takt's
// wizard with --dry-run, and leaves the install folder alone.
func TestInstallScriptDryRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh runs in a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	from := filepath.Join(dir, "dist")
	if err := os.MkdirAll(from, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		t.Skip("install.sh supports amd64 and arm64")
	}
	fake := "#!/bin/sh\necho \"wizard: $*\"\n"
	if err := os.WriteFile(filepath.Join(from, "takt-"+runtime.GOOS+"-"+arch), []byte(fake), 0o644); err != nil {
		t.Fatal(err)
	}
	installDir := filepath.Join(dir, "bin")
	cmd := exec.Command(sh, "../../install.sh", "--dry-run", "--coordinator", "--yes")
	cmd.Env = append(os.Environ(), "TAKT_FROM_DIR="+from, "TAKT_INSTALL_DIR="+installDir, "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	for _, want := range []string{"Would install takt", "Would add " + installDir + " to your PATH", "wizard: install-wizard --dry-run --coordinator --yes"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(installDir); err == nil {
		t.Errorf("a dry run made %s", installDir)
	}
}

// A per-user install where nothing starts the worker (a container with no
// systemd user manager) runs no first job: it would only wait its minute
// and fail. It says how to start the worker instead.
func TestFirstJobSkippedWhereNothingStartsTheWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows skips the first job for its own reason")
	}
	old := hasServiceManager
	hasServiceManager = func() bool { return false }
	t.Cleanup(func() { hasServiceManager = old })
	w := &wizard{}
	res := w.firstJob(nil, "box")
	if res.cause != "" || !strings.Contains(res.skipped, "takt worker serve") {
		t.Fatalf("got %+v, want it skipped with how to start the worker", res)
	}
}
