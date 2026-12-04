package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/hook"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/protect"
)

// fromHookLine is the first line of a job Takt's agent hook moved out of
// the agent's session, so the agent knows what happened to the command it
// typed: what is "command", or the git hook and the git subcommand that
// follows the checks ("pre-commit/commit").
func fromHookLine(what, id string) string {
	hook, verb, isGit := strings.Cut(what, "/")
	if !isGit {
		return fmt.Sprintf("takt: ran this as Takt job %s (the Takt hook moved it out of your session; `takt logs %s` has the full log)", id, id)
	}
	return fmt.Sprintf("takt: running the %s checks as Takt job %s (the Takt hook moved them out of your session); git %s follows if they pass, without running them again here", hook, id, verb)
}

// takt hook pre-tool: the coding agents' PreToolUse hook on their shell
// tool. It reads the event on stdin and moves a command that starts heavy
// work in the session into a Takt job (or denies it, with the takt run
// line to use instead). It always exits 0, so a hook that goes wrong
// never stops the agent.
func runHook(args []string) {
	if len(args) == 1 && args[0] == "pre-tool" {
		// A session that sees no fleet (a sandbox with its own HOME, a
		// machine not joined yet) runs its commands as typed: moved into
		// takt run, they would only be refused.
		if coord.SeesNoFleet(os.Getenv("TAKT_STATE_DIR")) {
			return
		}
		hook.PreTool(os.Stdin, os.Stdout, os.Getenv)
		return
	}
	if len(args) == 1 && args[0] == "session-start" {
		hook.SessionStart(os.Stdin, os.Stdout, os.Getenv, hook.Session{Protect: protectSession, Fleet: fleetReadiness})
		return
	}
	if len(args) >= 1 && args[0] == "check" {
		fs := newFlags("hook check")
		asJSON := defineJSONFlag(fs)
		parseFlags("hook check", fs, args[1:])
		noArgs("hook check", fs.Args())
		runHookCheck(*asJSON)
		return
	}
	// Exit 0 even here: an agent treats a hook that exits 2 as a block,
	// and a hook must never stop the agent.
	fmt.Fprintln(os.Stderr, "takt hook: say which: takt hook check, or takt hook pre-tool or session-start (Claude Code and Codex run these themselves). Run takt help hook for more.")
}

// protectSession is takt protect --self for the session hook: it moves
// the agent that runs the hook into takt-agents.slice.
func protectSession() (protected, supported bool, note string) {
	if runtime.GOOS != "linux" || !protect.HasSystemdUser() {
		return false, false, ""
	}
	res, err := protect.ProtectSelf(os.Getppid())
	if err != nil {
		return false, true, err.Error()
	}
	return res.Protected, true, res.Message
}

// fleetReadiness counts the fleet's machines that are ready for jobs, and
// those asleep, which Takt wakes when work needs them. It waits at most
// a few seconds: the hook runs before the session starts.
func fleetReadiness() (hook.Fleet, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := coord.NewClient(os.Getenv("TAKT_STATE_DIR")).Status(ctx)
	if err != nil {
		return hook.Fleet{}, err
	}
	f := hook.Fleet{Total: len(st.Machines)}
	for _, m := range st.Machines {
		switch m.State {
		case model.StateReady:
			f.Ready++
		case model.StateAsleep:
			f.Asleep++
		}
	}
	return f, nil
}

// takt hook check says, for each agent here that runs hooks, whether
// Takt's hooks are in place and whether the agent runs them (Codex runs it only
// once the person trusts it); it exits 1 when one won't.
func runHookCheck(asJSON bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		fatal(err)
	}
	lines, ok := install.HookCheck(home)
	if asJSON {
		if lines == nil {
			lines = []string{}
		}
		printJSON(struct {
			OK     bool     `json:"ok"`
			Agents []string `json:"agents"`
		}{ok, lines})
		if !ok {
			os.Exit(exitFailed)
		}
		return
	}
	if len(lines) == 0 {
		fmt.Println("takt: no agent here runs hooks (Claude Code and Codex do)")
	}
	for _, l := range lines {
		fmt.Println("takt: " + l)
	}
	if !ok {
		os.Exit(1)
	}
}
