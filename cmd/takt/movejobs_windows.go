package main

import (
	"flag"
	"time"

	"takt.now/takt/internal/sysinstall"
)

// On Windows the elevated PowerShell installer moves a per-user install
// (its Scheduled Tasks stop first); takt.exe moves nothing itself.

type moveFlags struct {
	running   *string
	wait      *time.Duration
	copyCache *bool
}

func addMoveFlags(fs *flag.FlagSet) moveFlags {
	return moveFlags{running: fs.String("running", "", ""), wait: fs.Duration("wait", 0, ""), copyCache: fs.Bool("copy-cache", false, "")}
}

func prepareMove(string, moveFlags) ([]sysinstall.MovedJob, []string, []sysinstall.PersonJob) {
	return nil, nil, nil
}

func askYesNo() func(string) bool { return nil }
