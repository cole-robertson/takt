package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/sysinstall"
	"takt.now/takt/internal/worker"
)

// The installer's first five minutes: what it says it will set up before
// it asks for an administrator (setupPlan), the one tiny job it runs on
// this machine once the machine is in a fleet (firstJob), and the
// numbered steps its summary ends with (nextSteps).

// Roles a machine takes in the plan.
const (
	roleUnknown = ""     // the person hasn't chosen yet: join a fleet, or start one
	roleNew     = "new"  // a new fleet: this machine runs the coordinator
	roleJoin    = "join" // a worker of another machine's fleet
)

// setupPlan is what installing Takt sets up on a machine.
type setupPlan struct {
	goos   string
	system bool     // for the whole machine, from boot (else for the person, from their login)
	role   string   // roleNew, roleJoin or roleUnknown
	person string   // who runs the installer, when Takt adds them to its group
	agents []string // the coding agents it teaches; nil when it teaches none
	clt    bool     // a Mac without Apple's Command Line Tools: they come too
	// firewall is the active firewall (firewalld, ufw) a coordinator here
	// opens its port in; "" for none.
	firewall string
	git      string // a Windows machine without Git for Windows: "winget" installs it, "manual" can't
	// windows is what a Windows machine's setup installs or turns on
	// (worker.WindowsSetupPlan), and windowsRestart that Windows restarts
	// afterwards for it.
	windows        []string
	windowsRestart bool
	// windowsSkip is what it leaves out and why ("QEMU (...): no winget or
	// Scoop here; install QEMU for Windows from ...").
	windowsSkip []string
	// power is what setup changes so Takt can sleep and wake a worker here
	// (sysinstall.PowerPlan); "" for nothing. Never on the coordinator's
	// machine, which never sleeps.
	power string
}

// lines are the plan's items, one thing each, in the words a person
// reading it before a password prompt needs.
func (p setupPlan) lines() []string {
	var out []string
	if p.system {
		out = append(out, "an account called takt, which runs Takt and its jobs")
	}
	coordinator, worker := "takt (the coordinator)", "takt-worker"
	switch {
	case p.goos == "darwin":
		coordinator, worker = "now.takt.coordinator", "now.takt.worker"
	case p.goos == "windows" && p.system:
		coordinator = "takt-coordinator (the coordinator)"
	}
	kind := map[string]string{"linux": "service", "darwin": "LaunchAgent", "windows": "Scheduled Task"}[p.goos]
	if p.system {
		kind = map[string]string{"linux": "service", "darwin": "LaunchDaemon", "windows": "Windows service"}[p.goos]
	}
	if kind == "" {
		kind = "service"
	}
	when := "started at boot"
	if !p.system {
		when = "running from your login"
	}
	switch p.role {
	case roleNew:
		out = append(out, fmt.Sprintf("two %ss, %s and %s, %s", kind, coordinator, worker, when))
	case roleJoin:
		out = append(out, fmt.Sprintf("one %s, %s, %s", kind, worker, when))
	default:
		out = append(out, fmt.Sprintf("the %s %s, %s, and %s if this machine starts a fleet", kind, worker, when, coordinator))
	}
	if p.goos == "linux" {
		out = append(out, "limits that keep jobs from taking your sessions' memory")
	}
	if p.system && p.firewall != "" && p.role != roleJoin {
		port, reach := fmt.Sprintf("TCP port %d", sysinstall.CoordinatorPort), "reach"
		if p.goos == "windows" {
			// Install-TaktSystem's discovery rule, beside the port's.
			port, reach = port+" and UDP 5353 (mDNS)", "find and reach"
		}
		line := fmt.Sprintf("%s opened in %s, so your other machines %s the coordinator", port, p.firewall, reach)
		if p.role != roleNew {
			line = fmt.Sprintf("%s opened in %s if this machine starts a fleet, so your other machines %s its coordinator", port, p.firewall, reach)
		}
		if p.goos == "windows" {
			line += ", on private networks only"
		}
		out = append(out, line)
	}
	if p.system && p.power != "" && p.role != roleNew {
		line := p.power
		if p.role == roleUnknown {
			line += ", if this machine joins a fleet"
		}
		out = append(out, line)
	}
	if p.system && p.person != "" && p.person != "root" && p.goos != "windows" {
		out = append(out, fmt.Sprintf("you (%s) in the group takt, so your agents reach Takt and --here jobs run as you", p.person))
	}
	if len(p.agents) > 0 {
		out = append(out, "Takt's skill and MCP server for "+andList(p.agents)+", and its hook where they run one")
	}
	if p.clt {
		out = append(out, "Apple's Command Line Tools, which jobs need for git")
	}
	switch {
	case len(p.windows) > 0:
		out = append(out, p.windows...)
	case p.git == "winget":
		out = append(out, "Git for Windows (jobs get their code with it)")
	}
	if p.windowsRestart {
		out = append(out, "then a restart of Windows, when it suits you: what setup turns on works after it")
	}
	return out
}

// print writes the plan: what Takt will set up (would, for a dry run),
// and who asks for a password.
func (p setupPlan) print(w func(string, ...any), would bool) {
	verb := "will"
	if would {
		verb = "would"
	}
	if p.system {
		w("Takt %s set up this machine for everyone, from boot:", verb)
	} else {
		w("Takt %s set up this machine for you, from your login:", verb)
	}
	for _, l := range p.lines() {
		w("  · %s", l)
	}
	if p.git == "manual" {
		w("Git for Windows, which jobs need, isn't here, and winget isn't available yet: install Git for Windows from https://git-scm.com, then run takt doctor.")
	}
	for _, s := range p.windowsSkip {
		if !strings.HasPrefix(s, "Git for Windows") || p.git != "manual" { // said just above
			w("Setup leaves out %s", s) // no full stop after its URL
		}
	}
	switch {
	case p.system && p.goos == "windows":
		// Its services listen as Takt's account, not in the person's
		// session, so Windows Firewall has nothing to ask them.
		w("Windows asks for an administrator once, in one User Account Control prompt.")
	case p.system || p.clt:
		w("sudo asks for your password once.")
	}
}

// andList joins names as a sentence does: "a", "a and b", "a, b and c".
func andList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// orList is andList with "or".
func orList(names []string) string {
	s := andList(names)
	if i := strings.LastIndex(s, " and "); i >= 0 {
		s = s[:i] + " or " + s[i+len(" and "):]
	}
	return s
}

// agentsHere are the coding agents the installer would teach, in the home
// of the person it teaches them for; nil when it teaches none.
func agentsHere(teach bool, person string) []string {
	if !teach {
		return nil
	}
	return install.FoundAgents(personHome(person))
}

// agentNames reads the agents' names back from a summary such as
// "Claude Code (skill + MCP + hook), Codex (skill + MCP)"; a summary that
// found none ("none found here (...)") names none.
func agentNames(summary string) []string {
	var names []string
	for _, part := range strings.Split(summary, "), ") {
		name, got, ok := strings.Cut(part, " (")
		if ok && name != "" && strings.HasPrefix(got, "skill") {
			names = append(names, strings.TrimSpace(name))
		}
	}
	return names
}

// nextSteps are the numbered steps the installer's summary ends with.
// agents are the coding agents it taught, codexTrust says Codex still
// waits to trust Takt's hook, newFleet that this machine runs the fleet,
// and tryJob that no first job ran here, so the person tries one.
func nextSteps(agents []string, codexTrust, newFleet, tryJob bool) []string {
	var steps []string
	if tryJob {
		steps = append(steps, "Run a first job: takt run -- echo hello")
	}
	if len(agents) > 0 {
		steps = append(steps, fmt.Sprintf("Start a new %s session. Open ones don't know about Takt yet.", orList(agents)))
	} else {
		steps = append(steps, "Teach your coding agents to use Takt: takt skill install.")
	}
	if codexTrust {
		steps = append(steps, `In Codex, open /hooks and trust "takt hook pre-tool".`)
	}
	if newFleet {
		steps = append(steps, "Add a machine: run this installer there, or from here: takt join <host>.")
	}
	return steps
}

// wrapLines breaks s into lines of at most width characters.
func wrapLines(s string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		if line != "" && len(line)+1+len(word) > width {
			lines = append(lines, line)
			line = word
			continue
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	return append(lines, line)
}

// firstJobResult is how the installer's first job went.
type firstJobResult struct {
	took    time.Duration // it ran and ended well in this time
	skipped string        // why no job ran ("" when one did, or failed)
	cause   string        // why it failed
	fix     string        // what to do about it
	waiting []string      // what some jobs still wait for here (Docker, a VM image)
}

func (r firstJobResult) ok() bool { return r.skipped == "" && r.cause == "" }

// say prints the result in a few calm lines.
func (r firstJobResult) say(w func(string, ...any)) {
	switch {
	case r.skipped != "":
		w("No first job ran here: %s.", r.skipped)
	case r.cause != "":
		w("The first job didn't run here: %s.", r.cause)
		if r.fix != "" {
			w("%s", r.fix)
		}
	default:
		w("First job ran here in %.1fs.", r.took.Seconds())
	}
	for _, s := range r.waiting {
		w("%s", s)
	}
}

// firstJobEnv is what the first job needs from the fleet and this machine.
type firstJobEnv struct {
	machines func(context.Context) ([]model.Machine, error)
	run      func(context.Context) (string, error) // runs the job, waits, and returns what takt run printed
	cancel   func(context.Context, string)         // cancels a job the installer stopped waiting for
	online   time.Duration                         // how long this machine's worker has to connect
	timeout  time.Duration                         // how long the job has to run
	logHint  string                                // where the worker's log is
	blocked  func() string                         // why the worker can't reach the coordinator, when this machine knows
	gitHere  func() bool                           // this machine has git now, whatever its worker said last
}

var jobIDPattern = regexp.MustCompile(`\b\d{8}-\d{6}-[0-9a-f]{8}\b`)

// checkFirstJob waits for this machine (name) to be online in its fleet,
// runs one tiny job on its worker, and says how it went.
func checkFirstJob(ctx context.Context, env firstJobEnv, name string) firstJobResult {
	deadline := time.Now().Add(env.online)
	var me *model.Machine
	for me == nil {
		ms, _ := env.machines(ctx)
		for i := range ms {
			if ms[i].Name == name && ms[i].Online {
				me = &ms[i]
			}
		}
		if me != nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if why := env.blocked(); why != "" {
				return firstJobResult{cause: "this machine's worker can't reach the coordinator", fix: why}
			}
			return firstJobResult{
				cause: fmt.Sprintf("this machine's worker hasn't connected to the coordinator in %s", env.online.Round(time.Second)),
				fix:   "Its log says why: " + env.logHint + ". takt status lists the machine once it connects.",
			}
		}
		time.Sleep(time.Second)
	}
	var res firstJobResult
	for _, it := range me.Readiness {
		if !it.Blocking {
			continue
		}
		if it.What == model.GitReadyWhat && env.gitHere != nil && env.gitHere() {
			// Installed a moment ago (a Mac's Command Line Tools): the
			// worker reads it again within half a minute.
			continue
		}
		line := fmt.Sprintf("Some jobs wait here for %s (%s).", it.What, it.Detail)
		if it.Fix != "" {
			line += " To fix it: " + it.Fix
		}
		res.waiting = append(res.waiting, line)
	}
	if me.Paused() {
		res.skipped = fmt.Sprintf("this machine runs no jobs until takt machine set %s --jobs on", name)
		return res
	}
	rctx, cancel := context.WithTimeout(ctx, env.timeout)
	defer cancel()
	start := time.Now()
	out, err := env.run(rctx)
	took := time.Since(start)
	switch {
	case rctx.Err() != nil:
		if id := jobIDPattern.FindString(out); id != "" && env.cancel != nil {
			env.cancel(ctx, id)
		}
		res.cause = fmt.Sprintf("it didn't finish in %s", env.timeout.Round(time.Second))
		res.fix = "takt status says what it waits for."
	case strings.Contains(out, "doesn't answer, so this job runs here"):
		res.cause = "takt couldn't reach the coordinator from here"
		res.fix = "takt doctor says whether the coordinator is up, and what to do if it isn't."
	case err != nil:
		res.cause = lastTaktLine(out)
		if res.cause == "" {
			res.cause = err.Error()
		}
		res.fix = "takt doctor checks this machine and says what it still needs."
	default:
		res.took = took
	}
	return res
}

// lastTaktLine is the last line takt itself printed, without its prefix.
func lastTaktLine(out string) string {
	last := ""
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "takt: "); ok {
			last = s
		}
	}
	return strings.TrimSuffix(last, ".")
}

// hasServiceManager says whether something here starts the worker for a
// per-user install; tests replace it.
var hasServiceManager = worker.HasServiceManager

// firstJob runs the installer's first job on this machine (name), through
// the client that reaches its fleet. On Windows the services start after
// the wizard ends (its installer's PowerShell starts them), so none runs,
// except in a new fleet's second step, which comes after them.
func (w *wizard) firstJob(client *coord.Client, name string) firstJobResult {
	if runtime.GOOS == "windows" && !w.windowsServicesUp {
		return firstJobResult{skipped: "Windows starts Takt's services once this installer ends"}
	}
	if !w.system && !hasServiceManager() {
		// A container, say: nothing starts the worker, so a first job would
		// only wait its minute and fail.
		return firstJobResult{skipped: "nothing starts its worker on this machine (it has no systemd user manager): run takt worker serve, and keep it running"}
	}
	prog, _ := os.Executable()
	asPerson := ""
	if os.Geteuid() == 0 {
		// The wizard under sudo: the job is the person's, as theirs would be.
		if w.person == "" || w.person == "root" {
			return firstJobResult{skipped: "it runs as the person who uses this machine, and the installer ran as root"}
		}
		asPerson = w.person
		prog = systemProgram()
	}
	env := firstJobEnv{
		machines: client.Machines,
		cancel:   func(ctx context.Context, id string) { _ = client.Cancel(ctx, id) },
		online:   time.Minute,
		timeout:  2 * time.Minute,
		logHint:  workerLogHint(w.system),
		blocked:  worker.LocalNetworkNote,
		gitHere:  gitship.Installed,
	}
	// On Windows Takt's service account can't run a job in the person's
	// folder (--here): sent from their home folder, it runs in one of
	// Takt's own, as takt run -- echo hello does there.
	here := runtime.GOOS != "windows"
	env.run = func(ctx context.Context) (string, error) {
		return runFirstJob(ctx, prog, asPerson, here)
	}
	w.say("\nRunning a first job here to check that it works...")
	return checkFirstJob(context.Background(), env, name)
}

// runFirstJob runs takt run (--here when here) with a tiny command, as
// person when one is named (from root), in their home folder.
func runFirstJob(ctx context.Context, prog, person string, here bool) (string, error) {
	args := []string{"run", "--name", "takt: first job", "--priority", "P1", "--timeout", "60", "--", "echo", "hello"}
	if here {
		args = append([]string{"run", "--here"}, args[1:]...)
	}
	var cmd *exec.Cmd
	home, _ := os.UserHomeDir()
	if person != "" {
		sudo, err := exec.LookPath("sudo")
		if err != nil {
			return "", fmt.Errorf("no sudo to run it as %s", person)
		}
		if h, _, _, err := sysinstall.LookupPerson(person); err == nil {
			home = h
		}
		cmd = exec.CommandContext(ctx, sudo, append([]string{"-u", person, "-H", "--", prog}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, prog, args...)
	}
	cmd.Dir = home
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// workerLogHint is where this machine's worker writes its log.
func workerLogHint(system bool) string {
	switch runtime.GOOS {
	case "darwin":
		if system {
			if sys, ok := paths.SystemInstall(); ok {
				return filepath.Join(sys.State, "worker.log")
			}
			return filepath.Join(paths.SystemLayout("darwin").State, "worker.log")
		}
		return "~/Library/Logs/takt-worker.log"
	case "windows":
		return filepath.Join(paths.StateDir(), "worker.log")
	}
	if system {
		return "journalctl -u takt-worker"
	}
	return "journalctl --user -u takt-worker"
}

// proveIt runs the first job on this machine (name) and says how it went.
func (w *wizard) proveIt(client *coord.Client, name string) {
	if runtime.GOOS == "windows" && !w.windowsServicesUp {
		return // its services start once the installer's PowerShell runs, after the wizard
	}
	r := w.firstJob(client, name)
	r.say(w.say)
	w.firstRan = r.ok()
	w.firstFailed = r.cause != ""
}

// personHome is the home of the person the installer works for: person's
// when it runs as root for them, else its own.
func personHome(person string) string {
	if os.Geteuid() == 0 && person != "" && person != "root" {
		if h, _, _, err := sysinstall.LookupPerson(person); err == nil {
			return h
		}
	}
	home, _ := os.UserHomeDir()
	return home
}

// plan is what this wizard sets up here, for the whole machine or not.
func (w *wizard) plan(system bool, role string) setupPlan {
	person := w.person
	if person == "" && os.Geteuid() != 0 {
		if u, err := user.Current(); err == nil {
			person = u.Username
		}
	}
	firewall, pw := "", ""
	if system && runtime.GOOS == "linux" {
		firewall = sysinstall.ActiveFirewall() // Linux's install opens the coordinator's port in it
	}
	if system && runtime.GOOS == "windows" {
		firewall = "Windows Firewall" // Install-TaktSystem's rule
	}
	if system {
		pw = sysinstall.PowerPlan()
	}
	var winItems, winSkip []string
	winRestart := false
	if runtime.GOOS == "windows" {
		// What the administrator step installs and turns on, read before
		// anyone approves it, and what it can't.
		winItems, winSkip, winRestart = worker.WindowsSetupPlan(system)
	}
	return setupPlan{
		windows:        winItems,
		windowsSkip:    winSkip,
		windowsRestart: winRestart,
		goos:           runtime.GOOS,
		system:         system,
		role:           role,
		person:         person,
		agents:         agentsHere(w.answers.agents != "off", w.person),
		clt:            !commandLineToolsPresent(),
		firewall:       firewall,
		git:            windowsGitPlan(),
		power:          pw,
	}
}

// wouldBeSystem says whether the installer would set Takt up for the whole
// machine here, as wholeMachine decides, without asking anything.
func wouldBeSystem(perUser, whole bool) bool {
	switch {
	case perUser:
		return false
	case runtime.GOOS != "windows" && sysinstall.Supported() != nil:
		return false
	}
	if _, ok := paths.SystemInstall(); ok {
		return true
	}
	if _, err := os.Stat(worker.LinkConfigPath()); err == nil {
		return false
	}
	if coordinatorRuns(coord.DefaultStateDir()) {
		return false
	}
	if runtime.GOOS == "darwin" && !whole {
		return false
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 && lookPath("sudo") == "" {
		return false
	}
	return true
}

// dryRun says what the installer would do here, and changes nothing: it
// looks for fleets on the network, as the installer does, and prints the
// plan.
func (w *wizard) dryRun(role string, perUser, whole bool) {
	w.say("Dry run: nothing on this machine changes.")
	stateDir := coord.DefaultStateDir()
	if coordinatorRuns(stateDir) {
		w.say("This machine runs a coordinator already, so the installer would change nothing. takt status shows its fleet.")
		return
	}
	if _, err := os.Stat(worker.LinkConfigPath()); err == nil {
		w.say("This machine is in a fleet already, so the installer would change nothing. takt status shows it.")
		return
	}
	if role == roleUnknown || w.fleet != "" {
		w.say("\nLooking for a Takt fleet on this network and your tailnet...")
		offers := findCoordinators(3 * time.Second)
		for _, o := range offers {
			w.say("Found the fleet on %s (%s, %s).", o.name, o.addr, o.via)
		}
		switch {
		case role != roleUnknown:
		case len(offers) == 0:
			w.say("No fleet found here, so the installer would start a new one on this machine.")
			role = roleNew
		case len(offers) == 1:
			w.say("The installer would ask whether to join it (you approve this machine there by a code) or start a new fleet here.")
		default:
			w.say("The installer would ask which fleet to join, or whether to start a new one here.")
		}
	}
	name := cleanName(w.name)
	if w.name == "" {
		name = cleanName(worker.DefaultMachineName())
	}
	w.say("This machine's name in the fleet would be %s.", name)
	system := wouldBeSystem(perUser, whole)
	if runtime.GOOS == "darwin" && !system && !perUser && !whole {
		w.say("On a Mac Takt runs for you, from your login, so it runs macOS VMs. --whole-machine runs it from boot instead, for Linux container jobs only.")
	}
	w.say("")
	w.plan(system, role).print(w.say, true)
	w.system = system
	w.sayMacNotes(name)
	if runtime.GOOS != "windows" {
		w.say("Then it would run a first job here, to check that it works.")
	}
	w.say("\nNothing changed. Run the installer again without --dry-run to set Takt up.")
}

// setupDryRun is takt setup --dry-run: what takt setup would set up here,
// with nothing changed.
func setupDryRun(perUser, whole, asCoordinator, noAgents bool) {
	w := &wizard{out: os.Stdout}
	if noAgents {
		w.answers.agents = "off"
	}
	w.say("Dry run: nothing on this machine changes.")
	_, systemInstalled := paths.SystemInstall()
	system := !perUser && sysinstall.Supported() == nil && (runtime.GOOS != "darwin" || whole || systemInstalled)
	role := roleNew
	if workerOf := sysinstall.WorkerOf(currentUser()); workerOf != "" && !asCoordinator {
		role = roleJoin
		w.say("This machine is a worker of %s, so takt setup keeps it one: no coordinator here.", workerOf)
	}
	w.say("")
	w.plan(system, role).print(w.say, true)
	w.say("\nNothing changed. Run takt setup without --dry-run to set Takt up.")
}

// systemSetupPlan is what takt setup says before it asks for sudo.
func systemSetupPlan(asCoordinator, noAgents bool) {
	w := &wizard{out: os.Stdout}
	if noAgents {
		w.answers.agents = "off"
	}
	role := roleNew
	if sysinstall.WorkerOf(currentUser()) != "" && !asCoordinator {
		role = roleJoin
	}
	w.plan(true, role).print(w.say, false)
	w.say("takt setup --user sets Takt up for you alone instead, with no administrator.")
}

// currentUser is who runs this takt.
func currentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}
