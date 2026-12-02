package main

import (
	"fmt"
	"os"

	"takt.now/takt/internal/hook"
)

// takt hook pre-tool: the coding agents' PreToolUse hook on their shell
// tool. It reads the event on stdin and denies a command that starts
// heavy work in the session, with the takt run line to use instead. It
// always exits 0, so a hook that goes wrong never stops the agent.
func runHook(args []string) {
	if len(args) == 1 && args[0] == "pre-tool" {
		hook.PreTool(os.Stdin, os.Stdout, os.Getenv)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: takt hook pre-tool (Claude Code and Codex run it before each shell command)")
}
