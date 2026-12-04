package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"takt.now/takt/internal/install"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/worker"
)

// takt agents setup|remove (hidden): teach this person's coding agents to
// use Takt, or take that back. A system install runs as root and its
// services as Takt's own account; the agents are the person's, so the
// root step hands this to them (teachAgentsAs), in their home with their
// PATH, where their claude and codex are.

func runAgents(args []string) {
	const usage = "usage: takt agents setup [--takt <program>] | takt agents remove"
	if len(args) == 0 {
		fatal(usageErr("agents", usage))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fatal(err)
	}
	switch args[0] {
	case "setup":
		fs := flag.NewFlagSet("agents setup", flag.ExitOnError)
		prog := fs.String("takt", "", "The takt the agents' MCP server runs (default: this one)")
		_ = fs.Parse(args[1:])
		if *prog == "" {
			worker.TeachAgents(os.Stdout)
			return
		}
		res, err := install.SetupAgents(home, *prog)
		if err != nil {
			fatal(err)
		}
		for _, n := range res.Notes {
			fmt.Println("takt: " + n)
		}
		fmt.Println("takt: coding agents: " + res.Summary())
	case "remove":
		removed, notes := install.RemoveAgents(home)
		for _, r := range removed {
			fmt.Println("takt: removed " + r)
		}
		for _, n := range notes {
			fmt.Println("takt: " + n)
		}
	default:
		fatal(usageErr("agents", usage))
	}
}

// systemProgram is the takt people run on a system install.
func systemProgram() string {
	if sys, ok := paths.SystemInstall(); ok {
		return sys.Program()
	}
	return paths.SystemLayout(runtime.GOOS).Program()
}

// teachAgentsAs runs takt agents setup as person (from root, through sudo,
// in a login shell for their PATH) and returns the summary it printed.
func teachAgentsAs(person, prog string, out io.Writer) string {
	return agentsAs(person, out, prog, "agents", "setup", "--takt", prog)
}

// removeAgentsAs is takt agents remove as person.
func removeAgentsAs(person, prog string, out io.Writer) {
	agentsAs(person, out, prog, "agents", "remove")
}

func agentsAs(person string, out io.Writer, prog string, args ...string) string {
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		fmt.Fprintf(out, "takt: couldn't reach %s's coding agents (no sudo): they run takt agents setup themselves\n", person)
		return "not set up (run takt agents setup)"
	}
	cmd := exec.Command(sudo, append([]string{"-u", person, "-i", "--", prog}, args...)...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.MultiWriter(out, &buf), out
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(out, "takt: %s's coding agents: %v (they run takt agents setup themselves)\n", person, err)
		return "not set up (run takt agents setup)"
	}
	summary := ""
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		if s, ok := strings.CutPrefix(sc.Text(), "takt: coding agents: "); ok {
			summary = s
		}
	}
	return summary
}
