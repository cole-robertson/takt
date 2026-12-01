package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"takt.now/takt/internal/protect"
)

func runProtect(args []string) {
	fs := flag.NewFlagSet("protect", flag.ExitOnError)
	self := fs.Bool("self", false, "Move the calling agent session into its own scope in takt-agents.slice")
	_ = fs.Parse(args)
	if !*self {
		fatal(errors.New("usage: takt protect --self"))
	}
	res, err := protect.ProtectSelf(os.Getppid())
	if err != nil {
		fatal(err)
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
