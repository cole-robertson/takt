package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/worker"
)

const skillUsage = `usage: takt skill install [--agents LIST] [--no-mcp] [--no-hook]
       takt skill status [--json]
       takt skill remove
       takt skill print`

// takt skill: Takt's skill, MCP server and hooks for the coding agents on
// this machine.
func runSkill(args []string) {
	if len(args) == 0 {
		fatal(errors.New(skillUsage))
	}
	switch args[0] {
	case "print":
		fmt.Print(install.SkillMarkdown())
	case "install":
		runSkillInstall(args[1:])
	case "status":
		runSkillStatus(args[1:])
	case "remove":
		runSkillRemove(args[1:])
	case "-h", "-help", "--help", "help":
		fmt.Println(skillUsage)
	default:
		fatal(fmt.Errorf("there's no takt skill %s\n%s", args[0], skillUsage))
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
	fs := flag.NewFlagSet("skill install", flag.ExitOnError)
	agents := fs.String("agents", "all", "The agents to set up, comma-separated: claude, codex, cursor, antigravity, agents (the shared ~/.agents folder), or all (every one found here)")
	noMCP := fs.Bool("no-mcp", false, "Don't register Takt's MCP server")
	noHook := fs.Bool("no-hook", false, "Don't add Takt's hooks (Claude Code, Codex): the one that sends heavy shell commands to Takt, and the one that protects each session as it starts")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt skill install [--agents LIST] [--no-mcp] [--no-hook]")
		fmt.Fprintln(os.Stderr, "Install or update Takt's skill, MCP server and hooks for the coding agents found here. It is safe to run again.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}
	opts := install.AgentInstall{NoMCP: *noMCP, NoHook: *noHook}
	if keys := install.ChosenAgents([]string{*agents}); !strings.EqualFold(strings.TrimSpace(*agents), "all") {
		for _, k := range keys {
			if _, ok := install.SkillTargets[k]; !ok {
				fatal(fmt.Errorf("there's no agent called %q here; use claude, codex, cursor, antigravity, agents, or all", k))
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
	fs := flag.NewFlagSet("skill status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "Print the report as JSON")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt skill status [--json]")
		fmt.Fprintln(os.Stderr, "Say, for each coding agent, whether it is found here and the state of Takt's skill, MCP server and hooks for it, then the command that fixes what isn't set up. In a repository, it reports the repository's own Takt files too (takt init --agents). It reads files only and changes nothing. It exits 1 when something needs fixing.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}
	home := userHome()
	r := install.CheckAgents(home, repoRootHere())
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(r)
	} else {
		fmt.Print(r.Format(home))
	}
	if !r.OK {
		os.Exit(1)
	}
}

func runSkillRemove(args []string) {
	fs := flag.NewFlagSet("skill remove", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt skill remove")
		fmt.Fprintln(os.Stderr, "Remove Takt's skill and hooks from every coding agent here, and the MCP servers Takt registered. A skill, hook or MCP server you added yourself stays. takt skill install adds them again.")
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}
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
