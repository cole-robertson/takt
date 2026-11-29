package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/protect"
)

func runProtect(args []string) {
	fs := flag.NewFlagSet("protect", flag.ExitOnError)
	self := fs.Bool("self", false, "Attach the calling agent session process tree to takt-agents.slice")
	pid := fs.Int("pid", 0, "Attach another running session's process tree (by PID) to takt-agents.slice")
	memLow := fs.String("memory-low", "", "MemoryLow guarantee for takt-agents.slice (default min(16G, 25% RAM))")
	jsonOut := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	var res protect.Result
	var err error
	if *pid > 0 {
		res, err = protect.ProtectSelf(*pid, *memLow)
	} else if *self {
		res, err = protect.ProtectSelf(os.Getppid(), *memLow)
	} else {
		res, err = protect.EnsureSlices(*memLow)
	}
	if err != nil {
		fatal(err)
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(res)
		return
	}
	fmt.Println(res.Message)
}

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	name := fs.String("name", "", "Agent name for the systemd scope (defaults to command name)")
	memHigh := fs.String("mem-high", "", "Optional MemoryHigh for this session scope (e.g. 12G)")
	memMax := fs.String("mem-max", "", "Optional MemoryMax for this session scope (e.g. 16G)")
	_ = fs.Parse(args)

	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fatal(fmt.Errorf("usage: takt agent [--name NAME] [--mem-high 12G] [--mem-max 16G] -- <cmd...>"))
	}
	if err := protect.RunAgent(*name, *memHigh, *memMax, cmdArgs); err != nil {
		fatal(err)
	}
}

func protectAfterAdd(m model.Machine) {
	if m.OS != "linux" {
		return
	}
	if m.SSHHost == "" || m.SSHHost == "local" {
		if res, err := protect.EnsureSlices(""); err == nil && res.Message != "" {
			fmt.Println("takt protect:", res.Message)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh", m.SSHHost, "$HOME/.local/bin/takt protect").CombinedOutput()
	if err == nil && len(out) > 0 {
		fmt.Printf("takt protect (%s): %s", m.Name, string(out))
	}
}
