package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
)

// takt init: how Takt runs this repository, a commented takt.yml, and,
// when the person wants it, the repository's own Takt files for agents.
func runProjectInit(args []string) {
	fs := newFlags("init")
	o := defineInitFlags(fs)
	parseFlags("init", fs, args)
	noArgs("init", fs.Args())
	withAgents, noAgents := o.agents, o.noAgents
	if *withAgents && *noAgents {
		fatal(usageErr("init", "--agents and --no-agents ask for opposite things: give one"))
	}
	target, _ := os.Getwd()
	root, err := gitship.RepoRoot(target)
	if err != nil || root == "" {
		// Nothing to set up outside a project, which isn't a failure:
		// say where takt init helps and what sets up the machine.
		fmt.Printf("takt init: %s isn't in a git repository; run it in a project, or run takt setup to set up this machine\n", target)
		return
	}
	image, dockerfile := "", ""
	cfg, _, _ := config.FindAndLoad(root)
	if cfg != nil {
		image, dockerfile = cfg.Image, cfg.Dockerfile
	}
	spec, err := container.Detect(root, image, dockerfile)
	if err != nil {
		fatal(err)
	}
	detected := ""
	if spec != nil {
		detected = spec.Source
	}
	fmt.Println(config.InitProject(root, detected))
	wrote, err := config.WriteStub(root)
	if err != nil {
		fatal(err)
	}
	if wrote {
		fmt.Println("Wrote takt.yml (all commented out): name jobs there, then takt run <job>.")
	}
	if !*noAgents {
		projectAgents(root, *withAgents, os.Stdin, isTerminal())
	}
}

// projectAgents adds the repository's Takt files for agents when yes says
// so, asks first on a terminal, and otherwise says how to add them. A
// repository that has them up to date hears nothing.
func projectAgents(root string, yes bool, in io.Reader, ask bool) {
	st := install.CheckProject(root)
	upToDate := st != nil
	if st != nil {
		for _, it := range st.Items {
			upToDate = upToDate && !it.NeedsFix()
		}
	}
	const what = "a pointer to Takt's skill in " + install.ProjectSkillPath + " and a Takt section in AGENTS.md"
	switch {
	case yes:
	case upToDate:
		return
	case ask:
		verb := "Add"
		if st != nil {
			verb = "Update"
		}
		fmt.Printf("%s %s, so teammates and cloud agents learn Takt from the repository? [y/N] ", verb, what)
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return
		}
	case st != nil:
		fmt.Println("This repository's Takt files for agents are out of date: takt init --agents updates them.")
		return
	default:
		fmt.Println("takt init --agents adds " + what + ", so teammates and cloud agents learn Takt from the repository.")
		return
	}
	changed, notes, err := install.SetupProject(root)
	for _, p := range changed {
		rel, _ := filepath.Rel(root, p)
		fmt.Println("Wrote " + filepath.ToSlash(rel) + ": commit it so teammates and cloud agents get it.")
	}
	for _, n := range notes {
		fmt.Println("takt: " + n)
	}
	if err != nil {
		fatal(err)
	}
	if len(changed) == 0 && len(notes) == 0 {
		fmt.Println("This repository's Takt files for agents are up to date.")
	}
}
