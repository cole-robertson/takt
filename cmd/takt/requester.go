package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// agents are the coding agents Takt names on the dashboard: the environment
// variables each sets, and what its process is called.
var agents = []struct {
	name string
	env  []string
	comm []string
}{
	{"Claude Code", []string{"CLAUDECODE", "CLAUDE_CODE", "CLAUDE_CODE_ENTRYPOINT"}, []string{"claude"}},
	{"Codex", []string{"CODEX_SANDBOX", "CODEX_SESSION", "CODEX_CI"}, []string{"codex"}},
	{"Antigravity", []string{"ANTIGRAVITY_AGENT", "ANTIGRAVITY_SESSION", "GEMINI_CLI"}, []string{"antigravity", "agy"}},
	{"Cursor", nil, []string{"cursor"}},
}

// requester names who submits a job: the coding agent it runs under, from
// its environment or, failing that, its ancestor processes; else the user.
// TAKT_SESSION tells sessions of the same agent apart (a terminal pane, a
// worktree); set it in whatever starts them.
func requester() string {
	who := agentFromEnv()
	if who == "" {
		who = agentFromAncestors()
	}
	if who == "" {
		who = os.Getenv("USER")
	}
	if who == "" {
		who = "cli"
	}
	if s := os.Getenv("TAKT_SESSION"); s != "" {
		return fmt.Sprintf("%s (%s)", who, s)
	}
	return who
}

func agentFromEnv() string {
	for _, a := range agents {
		for _, v := range a.env {
			if os.Getenv(v) != "" {
				return a.name
			}
		}
	}
	return ""
}

// agentFromAncestors walks up to 8 parent processes through /proc (Linux
// only; elsewhere there is none to read).
func agentFromAncestors() string {
	pid := os.Getppid()
	for range 8 {
		if pid <= 1 {
			return ""
		}
		comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		name := strings.ToLower(strings.TrimSpace(string(comm)))
		for _, a := range agents {
			for _, c := range a.comm {
				if name != "" && strings.Contains(name, c) {
					return a.name
				}
			}
		}
		pid = parentPID(pid)
	}
	return ""
}

// parentPID reads a process's parent from /proc/<pid>/stat, or 0.
func parentPID(pid int) int {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// The command name in parentheses may hold spaces: fields start after it.
	s := string(stat)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(f[1])
	return ppid
}
