package main

import (
	"fmt"
	"os"

	"takt.now/takt/internal/protect"
)

func runProtect(args []string) {
	fs := newFlags("protect")
	self := defineProtectFlags(fs)
	parseFlags("protect", fs, args)
	noArgs("protect", fs.Args())
	if !*self {
		fatal(usageErr("protect", "say which session: --self"))
	}
	res, err := protect.ProtectSelf(os.Getppid())
	if err != nil {
		fatal(err)
	}
	fmt.Println(res.Message)
}

func runAgent(args []string) {
	fs := newFlags("agent")
	o := defineAgentFlags(fs)
	parseFlags("agent", fs, args)
	name, memHigh, memMax := o.name, o.memHigh, o.memMax

	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fatal(usageErr("agent", "give the agent's command after --"))
	}
	if err := protect.RunAgent(*name, *memHigh, *memMax, cmdArgs); err != nil {
		fatal(err)
	}
}
