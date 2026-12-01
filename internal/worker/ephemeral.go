package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
)

// ephemeralEnv is set for a Windows job's own worker and what it runs.
const ephemeralEnv = "TAKT_EPHEMERAL_WORKER"

// runEphemeral is `takt worker ephemeral <join.json>`: a worker that lives
// for one job, in a Windows job's VM (winephemeral.go). It takes the
// identity on the join disc, dials the coordinator, and serves its link
// until the coordinator forgets it or the VM goes away. Nothing is
// installed: the VM is thrown away after the job.
func runEphemeral(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: takt worker ephemeral <join.json>")
		return 2
	}
	// First: its files are its own, never a system install's (paths).
	_ = os.Setenv(ephemeralEnv, "1")
	raw, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "takt worker ephemeral:", err)
		return 1
	}
	var j WinJoin
	if err := json.Unmarshal(raw, &j); err != nil || j.Machine == "" || j.Token == "" || len(j.URLs) == 0 {
		fmt.Fprintln(os.Stderr, "takt worker ephemeral: the join file is incomplete")
		return 2
	}
	if j.WorkerKey != "" {
		key := secrets.DefaultWorkerKeyPath()
		_ = os.MkdirAll(filepath.Dir(key), 0o700)
		if err := os.WriteFile(key, []byte(j.WorkerKey), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker ephemeral: the worker key:", err)
			return 1
		}
	}
	cfg := link.WorkerConfig{URL: j.URLs[0], URLs: j.URLs, Token: j.Token, Pin: j.Pin, Name: j.Machine}
	// The worker's subcommands (start, attach, collect-artifacts) read
	// the link config, as on any joined machine.
	data, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.MkdirAll(filepath.Dir(linkConfigPath()), 0o700)
	if err := os.WriteFile(linkConfigPath(), data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker ephemeral:", err)
		return 1
	}
	// What it runs (its probe among them) knows it is in a job's VM, which
	// runs no VMs of its own.
	_ = os.Setenv(ephemeralEnv, "1")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	hello := link.Hello{Machine: j.Machine, Version: model.BuildVersion, OS: runtime.GOOS, Arch: runtime.GOARCH}
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	logf("takt worker: %s (one job) connecting to %v", j.Machine, j.URLs)
	// It keeps dialing whatever happens to the network: nothing would start
	// it again (its boot task runs once), and a host's network may be gone
	// for minutes (a laptop's USB Ethernet resetting) while the coordinator
	// still waits for it. A regular worker gives up (ErrStuck) so that a
	// fresh process dials; here that process would be this one.
	for {
		err = link.Serve(ctx, cfg, hello, Handler(j.Machine), logf)
		if !errors.Is(err, link.ErrStuck) || ctx.Err() != nil {
			break
		}
		logf("takt worker: %v; dialing on", err)
	}
	if errors.Is(err, link.ErrRevoked) {
		logf("takt worker: the job is over")
		return 0
	}
	if err != nil && ctx.Err() == nil {
		logf("takt worker: %v", err)
		return 1
	}
	return 0
}
