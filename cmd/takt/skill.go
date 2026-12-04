package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/worker"
)

// takt skill: Takt's skill, MCP server and hooks for the coding agents on
// this machine.
func runSkill(args []string) {
	if len(args) == 0 {
		fatal(usageErr("skill", "say what to do: install, status, remove or print"))
	}
	switch args[0] {
	case "print":
		noArgs("skill print", args[1:])
		fmt.Print(install.SkillMarkdown())
	case "install":
		runSkillInstall(args[1:])
	case "status":
		runSkillStatus(args[1:])
	case "remove":
		runSkillRemove(args[1:])
	default:
		fatal(usageErr("skill", fmt.Sprintf("there's no skill command %q: use install, status, remove or print", args[0])))
	}
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		fatal(err)
	}
	return home
}

// repoRootHere is the git repository the working directory is in, or "".
func repoRootHere() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	root, err := gitship.RepoRoot(wd)
	if err != nil {
		return ""
	}
	return root
}

// tilde writes a path under home from ~.
func tilde(home, p string) string {
	if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
		return "~/" + filepath.ToSlash(rel)
	}
	return p
}

func runSkillInstall(args []string) {
	fs := newFlags("skill install")
	o := defineSkillInstallFlags(fs)
	parseFlags("skill install", fs, args)
	noArgs("skill install", fs.Args())
	agents, noMCP, noHook := o.agents, o.noMCP, o.noHook
	opts := install.AgentInstall{NoMCP: *noMCP, NoHook: *noHook}
	if keys := install.ChosenAgents([]string{*agents}); !strings.EqualFold(strings.TrimSpace(*agents), "all") {
		for _, k := range keys {
			if _, ok := install.SkillTargets[k]; !ok {
				fatal(usageErr("skill install", fmt.Sprintf("there's no agent called %q: use claude, codex, cursor, antigravity, agents, or all", k)))
			}
		}
		opts.Agents = keys
	}
	home := userHome()
	res, err := install.InstallAgents(home, worker.AgentProgram(), opts)
	for _, p := range res.SkillFiles {
		fmt.Println("Installed Takt's skill: " + tilde(home, p))
	}
	if len(res.MCP) > 0 {
		fmt.Println("Takt's MCP server is registered with: " + strings.Join(res.MCP, ", "))
	}
	for _, p := range res.HookFiles {
		fmt.Println("Installed Takt's hooks: " + tilde(home, p))
	}
	for _, n := range res.Notes {
		fmt.Println("takt: " + n)
	}
	if err != nil {
		fatal(err)
	}
	if len(res.SkillFiles) == 0 && len(res.Notes) == 0 {
		fmt.Println("takt: no coding agent found here; name one with --agents claude (or codex, cursor, antigravity)")
		return
	}
	fmt.Println("Start a new agent session to use it. takt skill status checks the setup.")
}

// takt skill status says, agent by agent, what Takt set up and what it
// didn't, with the command that fixes it; it exits 1 when something needs
// fixing.
func runSkillStatus(args []string) {
	fs := newFlags("skill status")
	asJSON := defineJSONFlag(fs)
	parseFlags("skill status", fs, args)
	noArgs("skill status", fs.Args())
	home := userHome()
	r := install.CheckAgents(home, repoRootHere())
	if *asJSON {
		printJSON(r)
	} else {
		fmt.Print(r.Format(home))
	}
	if !r.OK {
		os.Exit(exitFailed)
	}
}

func runSkillRemove(args []string) {
	noArgs("skill remove", args)
	home := userHome()
	removed, notes := install.RemoveAgents(home)
	for _, r := range removed {
		fmt.Println("Removed " + tilde(home, r))
	}
	for _, n := range notes {
		fmt.Println("takt: " + n)
	}
	if len(removed) == 0 && len(notes) == 0 {
		fmt.Println("takt: Takt has nothing installed for the agents here")
	}
}
