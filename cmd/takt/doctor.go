package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/worker"
)

// takt doctor: read-only checks of this machine, its coding agents and the
// project it runs in, each problem with the command that fixes it.

const (
	checkOK      = "ok"
	checkWarning = "warning"
	checkProblem = "problem"
	checkInfo    = "info"
	// checkGettingReady is what some jobs wait for that comes by itself
	// (a VM image downloading): no problem, and takt doctor exits 0.
	checkGettingReady = "getting-ready"
)

type check struct {
	Section string `json:"section"` // machine, agents or project
	Name    string `json:"name"`
	Status  string `json:"status"` // ok, warning, problem or info
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"` // the command that fixes it
}

type doctorReport struct {
	Machine  string  `json:"machine"`
	Project  string  `json:"project,omitempty"`
	Checks   []check `json:"checks"`
	Problems int     `json:"problems"`
	Warnings int     `json:"warnings"`
	// GettingReady counts what some jobs wait for that comes by itself.
	GettingReady int `json:"getting_ready"`
}

func runDoctor(stateDir string, args []string) {
	fs := newFlags("doctor")
	asJSON := defineJSONFlag(fs)
	parseFlags("doctor", fs, args)
	noArgs("doctor", fs.Args())
	// The version check says it once: no "the coordinator runs ..." line
	// from the client too.
	coord.SaySkew = func(string) {}

	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	r := doctorReport{Machine: thisMachineName()}
	r.Checks = append(r.Checks, machineChecks(stateDir)...)
	r.Checks = append(r.Checks, shadowChecks()...)
	r.Checks = append(r.Checks, agentChecks(home, repoRootHere())...)
	project, checks := projectChecks(cwd)
	r.Project = project
	r.Checks = append(r.Checks, checks...)
	for _, c := range r.Checks {
		switch c.Status {
		case checkProblem:
			r.Problems++
		case checkWarning:
			r.Warnings++
		case checkGettingReady:
			r.GettingReady++
		}
	}
	if *asJSON {
		printJSON(r)
	} else {
		writeDoctor(os.Stdout, r)
	}
	if r.Problems > 0 {
		os.Exit(exitFailed)
	}
}

// thisMachineName is this machine's name in its fleet.
func thisMachineName() string {
	names := thisMachineNames()
	return names[len(names)-1]
}

func writeDoctor(w io.Writer, r doctorReport) {
	titles := map[string]string{
		"machine": "This machine (" + r.Machine + ")",
		"agents":  "Coding agents",
		"project": "This project",
	}
	if r.Project != "" {
		titles["project"] = "This project (" + r.Project + ")"
	}
	marks := map[string]string{checkOK: "✓", checkWarning: "!", checkProblem: "✗", checkInfo: "·", checkGettingReady: "…"}
	section := ""
	for _, c := range r.Checks {
		if c.Section != section {
			if section != "" {
				fmt.Fprintln(w)
			}
			section = c.Section
			fmt.Fprintln(w, titles[section])
		}
		fmt.Fprintf(w, "  %s %s\n", marks[c.Status], c.Message)
		if c.Fix != "" {
			fmt.Fprintf(w, "      %s\n", c.Fix)
		}
	}
	fmt.Fprintln(w)
	ready := ""
	if r.GettingReady > 0 {
		ready = " This machine is still getting ready: some jobs wait until it's done, and nothing needs you."
	}
	switch {
	case r.Problems == 0 && r.Warnings == 0 && r.GettingReady > 0:
		fmt.Fprintln(w, "Nothing to fix."+ready)
	case r.Problems == 0 && r.Warnings == 0:
		fmt.Fprintln(w, "Everything is in order.")
	default:
		fmt.Fprintf(w, "%s, %s.%s\n", plural(r.Problems, "problem"), plural(r.Warnings, "warning"), ready)
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// restartLine is the command that restarts one of Takt's services here,
// "" where Takt can't say.
func restartLine(service string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if _, ok := paths.SystemInstall(); ok {
		return "sudo systemctl restart " + service
	}
	return "systemctl --user restart " + service
}

// noAnswerMessage is doctor's line for a coordinator that doesn't answer,
// naming which one: "The coordinator (fresh-debian, 192.168.77.10)
// doesn't answer."
func noAnswerMessage(err error) string {
	s := coord.UnreachablePlain(err)
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// needsSetup says whether a machine's worker reports something blocking.
func needsSetup(items []model.ReadyItem) bool {
	for _, r := range items {
		if r.Blocking {
			return true
		}
	}
	return false
}

func machineChecks(stateDir string) []check {
	mk := func(name, status, msg, fix string) check {
		return check{Section: "machine", Name: name, Status: status, Message: msg, Fix: fix}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := coord.NewClient(stateDir)
	st, err := client.Status(ctx)
	onCoordinator := stateDir != "" || coord.IsCoordinatorMachine(coord.DefaultStateDir())
	switch {
	case errors.Is(err, worker.ErrNotInGroup):
		return []check{mk("fleet", checkProblem, "This session isn't in Takt's group yet.",
			"Log out and back in, or run newgrp takt in this terminal. If you aren't one of Takt's people here, an administrator adds you with sudo takt system add-user $USER.")}
	case errors.Is(err, coord.ErrNotJoined):
		return []check{mk("fleet", checkProblem, "This machine is in no fleet.",
			"takt setup starts one here. takt join-command, on a coordinator's machine, prints the line that joins one.")}
	case err != nil && coord.Unreachable(err):
		fix := "Check that the coordinator's machine is on, and reachable from here."
		if onCoordinator {
			fix = restartLine("takt")
			if fix == "" {
				fix = "Start Takt's coordinator service, or run takt serve."
			}
		}
		return append([]check{mk("coordinator", checkProblem, noAnswerMessage(err), fix)}, localNetworkChecks()...)
	case err != nil:
		msg, _ := explain(err)
		return []check{mk("coordinator", checkProblem, "The coordinator turned down a status request: "+msg, "")}
	}

	var out []check
	if st.CoordinatorVersion == model.BuildVersion || st.CoordinatorVersion == "" {
		out = append(out, mk("version", checkOK, "takt "+model.BuildVersion+", the same as the coordinator", ""))
	} else {
		fix := "Workers update themselves to the coordinator's build. If this lasts, run Takt's installer again here."
		if onCoordinator {
			if r := restartLine("takt"); r != "" {
				fix = "takt drain && " + r
			}
		}
		out = append(out, mk("version", checkWarning, fmt.Sprintf("This takt is %s, and the coordinator runs %s.", model.BuildVersion, st.CoordinatorVersion), fix))
	}
	if c, ok := coordinatorGitCheck(st); ok {
		out = append(out, c)
	}

	var me *model.MachineStatus
	for _, name := range thisMachineNames() {
		for i := range st.Machines {
			if st.Machines[i].Name == name {
				me = &st.Machines[i]
			}
		}
	}
	// What it needed may be installed by now (doctor said how): have its
	// worker look again before saying so.
	if me != nil && me.Online && needsSetup(me.Readiness) {
		ctx, cancel := context.WithTimeout(context.Background(), coord.ProbeTimeout+5*time.Second)
		if ms, err := client.CheckAgain(ctx, me.Name); err == nil {
			me = &ms
		}
		cancel()
	}
	switch {
	case me == nil && onCoordinator:
		return append(out, mk("worker", checkProblem, "This machine's worker hasn't joined its coordinator, so it runs no jobs.", "takt setup"))
	case me == nil:
		out = append(out, mk("worker", checkProblem, "The fleet doesn't list this machine.", "Run Takt's installer again here."))
		return append(out, localNetworkChecks()...)
	case !me.Online:
		fix := restartLine("takt-worker")
		if fix == "" {
			fix = "Start Takt's worker service, or run takt setup again."
		}
		out = append(out, mk("worker", checkProblem, "This machine's worker isn't connected ("+machineStateLine(me.Machine)+").", fix))
		out = append(out, localNetworkChecks()...)
	case me.Paused():
		out = append(out, mk("worker", checkInfo, "Worker connected. Run jobs here is off, so the fleet sends it no jobs.", "takt machine set "+me.Name+" --jobs on"))
	default:
		state := me.MachineState()
		if state == model.StateReady || state == "" {
			out = append(out, mk("worker", checkOK, "Worker connected and ready for jobs", ""))
		} else if state == model.StateGettingReady {
			out = append(out, mk("worker", checkInfo, "Worker connected, "+state, "")) // its notes below say what for
		} else {
			out = append(out, mk("worker", checkWarning, "Worker connected, "+state, ""))
		}
	}
	_, system := paths.SystemInstall()
	return append(out, wslListNote(readinessChecks(me.Readiness), runtime.GOOS == "windows" && system)...)
}

// wslDistroNote is what a Windows machine's Linux VM line in takt doctor
// adds on a whole-machine install, where the distro is Takt's account's:
// wsl -l -v in the person's own window said "has no installed
// distributions", which read as WSL having failed.
const wslDistroNote = "Its WSL distro, takt-linux, is Takt's account's, so wsl -l -v in your own window doesn't list it."

// wslListNote adds wslDistroNote to the Linux VM's lines that have no fix
// of their own, on a whole-machine Windows install (systemWindows).
func wslListNote(checks []check, systemWindows bool) []check {
	if !systemWindows {
		return checks
	}
	for i := range checks {
		if checks[i].Name == "Linux VM" && checks[i].Fix == "" {
			checks[i].Fix = wslDistroNote
		}
	}
	return checks
}

// coordinatorGitCheck is the problem of a coordinator with no git: it takes
// no project's snapshot, so every job from a project fails at once, while
// its machines look ready.
func coordinatorGitCheck(st model.StatusSummary) (check, bool) {
	if st.CoordinatorGitFix == "" {
		return check{}, false
	}
	return check{Section: "machine", Name: "coordinator git", Status: checkProblem,
		Message: "The coordinator has no git, so no job from a project starts: it takes their code with git.",
		Fix:     st.CoordinatorGitFix}, true
}

// readinessChecks are a machine's readiness notes as checks: what needs a
// fix is a problem, what comes by itself (a download under way, something
// the worker picks up) is getting ready, as model.MachineState tells them.
func readinessChecks(items []model.ReadyItem) []check {
	var out []check
	for _, r := range items {
		status, msg := checkWarning, r.What+": "+r.Detail
		switch {
		case r.Blocking && r.Fix == "" && strings.HasPrefix(r.Detail, model.SetupFailed):
			// Takt tries again by itself, but it failed: a problem.
			status = checkProblem
		case r.Blocking && r.Fix == "":
			status, msg = checkGettingReady, "Getting ready: "+msg
		case r.Blocking:
			status = checkProblem
		case r.Info:
			status = checkInfo
		}
		out = append(out, check{Section: "machine", Name: r.What, Status: status, Message: msg, Fix: r.Fix})
	}
	return out
}

// localNetworkNote says what to do when macOS keeps this Mac's worker off
// the local network, "" when it doesn't. A worker that connects says so
// itself, as a readiness note; one that never connects leaves only its
// marker file. A variable, so tests can set it.
var localNetworkNote = worker.LocalNetworkNote

func localNetworkChecks() []check {
	if note := localNetworkNote(); note != "" {
		return []check{{Section: "machine", Name: "Local Network", Status: checkProblem, Message: note}}
	}
	return nil
}

// agentChecks is install.CheckAgents' report, the one takt skill status
// prints, as takt doctor's checks: a line for each coding agent found
// here, and one for the repository's own Takt files when root has them.
func agentChecks(home, root string) []check {
	r := install.CheckAgents(home, root)
	var out []check
	for _, a := range r.Agents {
		if !a.Found {
			continue
		}
		status := checkOK
		var parts []string
		fix := ""
		for _, it := range a.Items {
			part, st, needsInstall := agentItemCheck(it)
			if part == "" {
				continue
			}
			parts = append(parts, part)
			if st == checkProblem || (st == checkWarning && status == checkOK) {
				status = st
			}
			if needsInstall {
				fix = "takt skill install --agents " + a.Key
			}
		}
		out = append(out, check{Section: "agents", Name: a.Key, Status: status, Message: a.Name + ": " + strings.Join(parts, ", "), Fix: fix})
	}
	if r.Project != nil {
		status, fix := checkOK, ""
		var parts []string
		for _, it := range r.Project.Items {
			parts = append(parts, it.Kind+" "+it.State)
			if it.NeedsFix() {
				status, fix = checkWarning, "takt init --agents"
			}
		}
		out = append(out, check{Section: "agents", Name: "repository", Status: status, Message: "This repository's Takt files for agents: " + strings.Join(parts, ", "), Fix: fix})
	}
	if len(out) == 0 {
		return []check{{Section: "agents", Name: "agents", Status: checkInfo, Message: "No coding agent found here (Claude Code, Codex, Cursor, Antigravity)"}}
	}
	return append(out, check{Section: "agents", Name: "sessions", Status: checkInfo, Message: "Agent sessions started before a change to these don't see it: start a new one."})
}

// agentItemCheck words one of install.CheckAgents' items for takt doctor:
// its part of the agent's line, how bad it is, and whether takt skill
// install fixes it. An item Takt can't set up for that agent says nothing.
func agentItemCheck(it install.StatusItem) (part, status string, needsInstall bool) {
	switch it.Kind {
	case "skill":
		switch it.State {
		case install.StateCurrent:
			return "skill current", checkOK, false
		case install.StateOutdated:
			return "skill outdated", checkWarning, true
		case install.StateMissing:
			return "no skill", checkProblem, true
		case install.StateForeign:
			return "a skill that isn't Takt's in Takt's place", checkWarning, false
		}
		return "skill unreadable", checkWarning, false
	case "mcp":
		switch it.State {
		case install.StateRegistered:
			return "MCP server", checkOK, false
		case install.StateMissing:
			return "no MCP server", checkWarning, true
		case install.StateForeign:
			return "another MCP server named takt", checkWarning, false
		case install.StateUnsupported:
			return "", checkOK, false
		}
		return "MCP server unknown", checkWarning, false
	case "hook":
		switch it.State {
		case install.StateCurrent:
			return "hooks", checkOK, false
		case install.StateMissing:
			return "no hooks", checkProblem, true
		case install.StateOutdated:
			return "hooks outdated", checkWarning, true
		case install.StateUntrusted:
			return "hooks not trusted yet: " + install.CodexTrustHow, checkProblem, false
		case install.StateDisabled:
			return "hooks turned off: turn them on again in /hooks", checkProblem, false
		case install.StateUnknown:
			return "hooks trust unknown: see /hooks", checkWarning, false
		case install.StateUnsupported:
			return "", checkOK, false
		}
		return "hooks unreadable", checkProblem, false
	}
	return "", checkOK, false
}

// projectChecks checks the project dir is in: its image and its takt.yml.
func projectChecks(dir string) (project string, out []check) {
	mk := func(name, status, msg, fix string) check {
		return check{Section: "project", Name: name, Status: status, Message: msg, Fix: fix}
	}
	root, err := gitship.RepoRoot(dir)
	if err != nil || root == "" {
		return "", []check{mk("project", checkInfo, "Not in a project. Run takt doctor in one to check it too.", "")}
	}
	project = gitship.ProjectName(root)
	cfg, _, cfgErr := config.FindAndLoad(root)
	if cfgErr != nil {
		out = append(out, mk("takt.yml", checkProblem, "takt.yml: "+cfgErr.Error(), ""))
	}
	image, dockerfile := "", ""
	if cfg != nil {
		image, dockerfile = cfg.Image, cfg.Dockerfile
	}
	spec, err := container.Detect(root, image, dockerfile)
	switch {
	case err != nil:
		out = append(out, mk("image", checkProblem, "Image: "+err.Error(), ""))
	case spec == nil:
		out = append(out, mk("image", checkWarning, "No image, so this project's jobs run only on this machine.",
			"Ask your agent to give the project a devcontainer, or write .devcontainer/Dockerfile. takt init says more."))
	default:
		out = append(out, mk("image", checkOK, "Image: "+spec.Source, ""))
	}
	switch {
	case cfg == nil && cfgErr == nil:
		out = append(out, mk("takt.yml", checkInfo, "No takt.yml. It's optional: takt init writes one to fill in.", ""))
	case cfg != nil:
		out = append(out, mk("takt.yml", checkOK, fmt.Sprintf("takt.yml: %s", plural(len(cfg.JobNames()), "job")), ""))
	}
	return project, out
}
