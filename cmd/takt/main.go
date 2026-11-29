package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	mcpserver "takt.now/takt/internal/mcp"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	stateDir := os.Getenv("TAKT_STATE_DIR")

	switch sub {
	case "worker":
		os.Exit(worker.RunCLI(args))
	case "serve":
		runServe(stateDir, args)
	case "init":
		runProjectInit(args)
	case "setup":
		runMachineSetup(args)
	case "add":
		fatal(fmt.Errorf("takt add is gone: run takt join-command and run the line it prints on the machine (ssh <host> '<line>' works)"))
	case "machines":
		runMachines(stateDir)
	case "join-command":
		line, hosts, err := coord.NewClient(stateDir).JoinCommand(context.Background())
		if err != nil {
			fatal(err)
		}
		fmt.Println("Run this on the machine to join it (or: ssh <host> '<line>'). The token works once.")
		fmt.Println()
		fmt.Println(line)
		if len(hosts) > 1 {
			fmt.Println()
			fmt.Printf("Off this network, replace %s with %s. The worker tries every address.\n", hosts[0], strings.Join(hosts[1:], " or "))
		}
	case "sleep":
		if len(args) != 1 {
			fatal(fmt.Errorf("usage: takt sleep <machine>"))
		}
		if err := coord.NewClient(stateDir).Sleep(context.Background(), args[0]); err != nil {
			fatal(err)
		}
		fmt.Printf("takt: %s is going to sleep; takt wake %s brings it back\n", args[0], args[0])
	case "wake":
		if len(args) != 1 {
			fatal(fmt.Errorf("usage: takt wake <machine>"))
		}
		fmt.Printf("takt: waking %s…\n", args[0])
		took, err := coord.NewClient(stateDir).Wake(context.Background(), args[0])
		if err != nil {
			fatal(err)
		}
		fmt.Printf("takt: %s is awake (%s)\n", args[0], took.Round(time.Second))
	case "machine":
		runMachineSet(stateDir, args)
	case "remove":
		if len(args) != 1 {
			fatal(fmt.Errorf("usage: takt remove <machine>"))
		}
		if err := coord.NewClient(stateDir).RemoveMachine(context.Background(), args[0]); err != nil {
			fatal(err)
		}
		fmt.Printf("takt: removed %s; a joined worker uninstalls itself when it next connects\n", args[0])
	case "submit":
		runSubmit(stateDir, args, false)
	case "run":
		runSubmit(stateDir, args, true)
	case "wait":
		runWait(stateDir, args)
	case "logs":
		runLogs(stateDir, args)
	case "cancel":
		runCancel(stateDir, args)
	case "unpin":
		runUnpin(stateDir, args)
	case "pull":
		runPull(stateDir, args)
	case "skill":
		runSkill(args)
	case "drain":
		if err := coord.NewClient(stateDir).Drain(context.Background()); err != nil {
			fatal(err)
		}
		fmt.Println("takt coordinator drained (0 running jobs; safe to restart)")
	case "status":
		runStatus(stateDir, args)
	case "doctor":
		runDoctor(stateDir, args)
	case "protect":
		runProtect(args)
	case "agent":
		runAgent(args)
	case "mcp":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := mcpserver.ServeStdio(ctx, stateDir); err != nil {
			fatal(err)
		}
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "takt: unknown command %q\n", sub)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Println(`takt: the software factory floor for your agents

Commands:
  takt init                     Set up SSH key, coordinator service, and agent skill
  takt serve                    Run the coordinator daemon
  takt add <ssh-host> [flags]   Deploy takt to a machine, probe it, and register it
  takt machines                 List registered machines and capabilities
  takt run [flags] -- <cmd>     Submit a job, wait for completion, and print logs
  takt submit [flags] -- <cmd>  Submit a job and print its ID immediately
  takt wait <job-id>            Block until a job finishes
  takt pull <job-id>            Fetch and apply a job's code result commit
  takt skill install [flags]    Install the version-matched Takt skill for your coding agents
  takt logs <job-id>            Print a job's output log
  takt cancel <job-id>          Cancel a queued or running job
  takt unpin <job-id|--all>     Move queued --here job(s) to any worker that fits
  takt status [--json]          Show fleet status, latency, and wasted machine-hours
  takt mcp                      Run the stdio MCP server
  takt join-command             Print a one-line command that joins a machine as a worker
  takt remove <machine>         Remove a machine; its worker uninstalls itself
  takt sleep|wake <machine>     Put a machine to sleep, or wake it with a magic packet
  takt machine set <m> --auto-sleep on|off   Sleep it when idle, wake it when work needs it
  takt worker <serve|join|...>  The worker service and the subcommands the coordinator runs`)
}

func runServe(stateDir string, args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	defaultWeb := coord.DefaultWebAddr
	if envWeb, ok := os.LookupEnv("TAKT_WEB_ADDR"); ok {
		defaultWeb = envWeb
	}
	webAddr := fs.String("web", defaultWeb, "Address for local live SSE dashboard (empty to disable; e.g. 0.0.0.0:7742 to share)")
	linkAddr := fs.String("link", coord.DefaultLinkAddr, "Address workers dial in on and fetch the installer from (empty to disable)")
	_ = fs.Parse(args)

	c, err := coord.New(coord.Config{StateDir: stateDir})
	if err != nil {
		fatal(err)
	}
	defer c.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *webAddr != "" {
		go func() {
			if err := c.ServeWeb(ctx, *webAddr); err != nil {
				fmt.Fprintf(os.Stderr, "takt web dashboard (%s): %v\n", *webAddr, err)
			}
		}()
		fmt.Printf("takt live dashboard on http://%s\n", *webAddr)
	}
	if *linkAddr != "" {
		go func() {
			if err := c.ServeLink(ctx, *linkAddr); err != nil {
				fmt.Fprintf(os.Stderr, "takt worker links (%s): %v\n", *linkAddr, err)
			}
		}()
		fmt.Printf("takt workers dial in on %s\n", *linkAddr)
	}
	fmt.Printf("takt coordinator listening on %s\n", coord.SocketPath(stateDir))
	if err := c.ServeUnix(ctx); err != nil {
		fatal(err)
	}
}

func runProjectInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	dir := fs.String("dir", "", "Repository directory (defaults to current working directory)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt init [--dir DIR]")
		fmt.Fprintln(os.Stderr, "Say how Takt runs this repository: in its devcontainer or Dockerfile, or on the host.")
		fmt.Fprintln(os.Stderr, "For machine setup (SSH key, coordinator service, takt protect, skills), run: takt setup")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	target := *dir
	if target == "" {
		target, _ = os.Getwd()
	}
	root, err := gitship.RepoRoot(target)
	if err != nil || root == "" {
		fatal(fmt.Errorf("takt init must be run inside a git repository (for machine setup, use: takt setup)"))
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
		if cfg.HasHostSetup() && (detected == "Dockerfile" || detected == "Containerfile") {
			fmt.Printf("%s: has a %s, but takt.toml's requires and [prepare] keep jobs on the host; remove them to run in it\n", filepath.Base(root), detected)
			return
		}
	}
	fmt.Println(config.InitProject(root, detected))
}

func runMachineSetup(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt setup")
		fmt.Fprintln(os.Stderr, "Install Takt on this machine: SSH key, coordinator service, takt protect slices, and agent skills.")
	}
	_ = fs.Parse(args)
	exe, _ := os.Executable()
	if err := install.Init(exe); err != nil {
		fatal(err)
	}
}

func runMachines(stateDir string) {
	ms, err := coord.NewClient(stateDir).Machines(context.Background())
	if err != nil {
		fatal(err)
	}
	for _, m := range ms {
		label := displayMachineName(m)
		state := "online"
		if !m.Online {
			if m.Asleep() {
				state = "asleep since " + m.AsleepSince.Local().Format("15:04")
			} else if m.WaitingForLogin() {
				state = "waiting for login since " + m.ShutDownAt.Local().Format("15:04")
			} else if !m.OfflineSince.IsZero() {
				state = "offline since " + m.OfflineSince.Local().Format("15:04")
			} else {
				state = "offline"
			}
		} else if time.Now().Before(m.CooldownUntil) {
			state = "cooldown"
		} else if st := m.MachineState(); st != model.StateReady {
			state = st
		}
		fmt.Printf("%-18s %-20s %s/%-6s %2d cores  %5d/%5d MB avail  features=%s\n",
			label, state, m.OS, m.Arch, m.EffectiveCores(), m.MemAvailMB, m.MemTotalMB, strings.Join(m.Features, ","))
		for _, r := range m.Readiness {
			line := "    · " + r.What + ": " + r.Detail
			if r.Fix != "" {
				line += " (fix: " + r.Fix + ")"
			}
			fmt.Println(line)
		}
	}
}

func runSubmit(stateDir string, args []string, block bool) {
	fs := flag.NewFlagSet("submit", flag.ExitOnError)
	prioStr := fs.String("priority", "P1", "Priority class: P0 (urgent/ship), P1 (check, default), P2 (explore), P3 (idle)")
	cores := fs.Int("cores", 0, "CPU cores needed (omit to auto-size from history, default 1)")
	mem := fs.String("mem", "", "RAM needed (e.g. 512M, 4G; omit to auto-size from history, default 512M)")
	gpuMem := fs.Int("gpu-mem", 0, "GPU VRAM needed in MB")
	features := fs.String("feature", "", "What the job needs, comma-separated, never a machine: darwin (macOS VM), xcode, ios-simulator, gpu, cuda, arm64, amd64. Leave it out by default")
	here := fs.Bool("here", false, "Run on this machine, in the working directory as it is: only for this machine's running services (a dev server you look at, the local database, a browser against the local app) or attached devices")
	exclusive := fs.Bool("exclusive", false, "Require machine to be idle")
	kind := fs.String("kind", "", "Job kind/name for history and dashboard")
	jobName := fs.String("name", "", "Job name (alias of --kind)")
	cwd := fs.String("cwd", "", "Working directory (defaults to current dir)")
	groupID := fs.String("group", "", "Group ID")
	failFast := fs.Bool("fail-fast", false, "Cancel group siblings on failure")
	supersede := fs.String("supersede", "", "Supersede key")
	noCache := fs.Bool("no-cache", false, "Bypass pass cache and dedupe")
	canary := fs.String("canary", "", "Run with this staged takt build (deploy canary; implies --no-cache)")
	timeoutSec := fs.Int("timeout", 3600, "Timeout in seconds")
	forceLocal := fs.Bool("local", false, "Old spelling of --here")
	// Takt's own tools (the deploy canary) run a job on one machine on
	// purpose; agents never see this, and place by needs instead.
	var pinMachine *string
	if os.Getenv("TAKT_OPERATOR") == "1" {
		pinMachine = fs.String("machine", "", "Operator only: run on this machine (Takt's own canary)")
	}
	hostMode := fs.Bool("host", false, "Run on a worker's host instead of the project's container")
	afterJob := fs.String("after", "", "Start from this earlier job's result commit")
	var inputs, artifacts, envSpecs stringListFlag
	fs.Var(&envSpecs, "env", "Forward plain env var NAME or NAME=VALUE to the job (repeatable; secrets stay in [secrets])")
	fs.Var(&inputs, "input", "Non-code input file to ship to the worker (repeatable)")
	fs.Var(&artifacts, "artifact", "Output artifact path or glob to copy back (repeatable)")
	_ = fs.Parse(args)

	cmdParts := fs.Args()
	if len(cmdParts) == 0 {
		fatal(fmt.Errorf("missing command after --"))
	}
	prio, err := model.ParsePriority(*prioStr)
	if err != nil {
		fatal(err)
	}
	if *cwd == "" {
		*cwd, _ = os.Getwd()
	} else {
		if st, err := os.Stat(*cwd); err != nil || !st.IsDir() {
			fatal(fmt.Errorf("working directory does not exist: %s", *cwd))
		}
	}
	var featList []string
	hasLocalFeature := *here || *forceLocal
	if *forceLocal {
		fmt.Fprintln(os.Stderr, "takt: --local is now --here")
	}
	if *features != "" {
		for _, f := range strings.Split(*features, ",") {
			f = strings.TrimSpace(f)
			switch {
			case f == "":
			case strings.HasPrefix(f, "on:"):
				fatal(coord.ErrPinnedToMachine)
			case f == "local":
				fmt.Fprintln(os.Stderr, "takt: --feature local is now --here")
				hasLocalFeature = true
			default:
				featList = append(featList, f)
			}
		}
	}
	pinSource := ""
	switch {
	case hasLocalFeature:
		pinSource = "--here, set by the submitter"
	case len(featList) > 0:
		pinSource = "needs " + strings.Join(featList, ",") + ", set by the submitter"
	}
	operatorPin := ""
	if pinMachine != nil && *pinMachine != "" {
		operatorPin = *pinMachine
		pinSource = "--machine " + operatorPin + " (operator)"
	}

	commandStr := joinCommandArgs(cmdParts)
	resolvedEnv := resolveEnvFlags(envSpecs)
	effectiveKind := *kind
	if effectiveKind == "" {
		effectiveKind = *jobName
	}
	project := filepath.Base(*cwd)
	if root, rerr := gitship.RepoRoot(*cwd); rerr == nil && root != "" {
		project = filepath.Base(root)
	}
	jobReq := model.Job{
		Command:      commandStr,
		WorkDir:      *cwd,
		Env:          resolvedEnv,
		Kind:         effectiveKind,
		PinSource:    pinSource,
		Here:         hasLocalFeature,
		PinMachine:   operatorPin,
		Project:      project,
		RequestedBy:  detectRequester(),
		Priority:     prio,
		GroupID:      *groupID,
		FailFast:     *failFast,
		SupersedeKey: *supersede,
		NoCache:      *noCache || *canary != "",
		Canary:       *canary,
		TimeoutSec:   *timeoutSec,
		Inputs:       inputs,
		Artifacts:    artifacts,
		AfterJobID:   *afterJob,
		Detached:     !block,
		SubmitterPID: os.Getpid(),
		Needs: model.Needs{
			Cores:     *cores,
			MemMB:     parseMemMB(*mem),
			GPUMemMB:  *gpuMem,
			Features:  featList,
			Exclusive: *exclusive,
		},
	}

	// Ship any git repo to any eligible worker, in the project's own container
	// by default (its Dockerfile, devcontainer or takt.toml image).
	client := coord.NewClient(stateDir)
	if hasLocalFeature {
		if w := warnLocalPin(client, *cwd, project); w != "" {
			fmt.Fprintln(os.Stderr, w)
		}
	}
	if !hasLocalFeature {
		machines, _ := client.Machines(context.Background())
		sealed, shipErr := coord.ShipProject(stateDir, machines, &jobReq, *hostMode)
		if shipErr != nil {
			fatal(shipErr)
		}
		jobReq.SealedSecrets = sealed
	}

	j, err := client.Submit(context.Background(), jobReq)
	if err != nil {
		if block {
			// Instant fallback: if the coordinator is unreachable, run locally under a
			// native systemd scope with the same memory cap and say so.
			memMB := parseMemMB(*mem)
			fmt.Fprintf(os.Stderr, "takt: coordinator unreachable (%v); running locally under native limits (mem=%dMB)\n", err, memMB)
			res := worker.Exec(context.Background(), worker.ExecRequest{
				JobID:      fmt.Sprintf("local-%d", time.Now().Unix()),
				Command:    commandStr,
				WorkDir:    *cwd,
				Env:        resolvedEnv,
				Cores:      *cores,
				MemMB:      memMB,
				Priority:   prio,
				TimeoutSec: *timeoutSec,
			}, os.Stdout)
			if res.ExitCode != 0 {
				os.Exit(res.ExitCode)
			}
			return
		}
		fatal(err)
	}
	if !block {
		fmt.Printf("%s %s\n", j.ID, j.State)
		return
	}
	done, err := coord.NewClient(stateDir).Wait(context.Background(), j.ID)
	if err != nil {
		fatal(err)
	}
	if logs, err := coord.NewClient(stateDir).Logs(context.Background(), done.ID); err == nil && logs != "" {
		fmt.Print(logs)
	}
	if done.ResultCommit != "" {
		fmt.Fprintf(os.Stderr, "takt: code result commit %s (apply with: takt pull %s)\n", done.ResultCommit[:9], done.ID)
	} else if done.SnapshotRef != "" {
		fmt.Fprintf(os.Stderr, "takt: no code changes\n")
	}
	detail := fmt.Sprintf("exit %d", done.ExitCode)
	if done.State != model.StateDone && done.Reason != "" && done.Reason != detail {
		detail = done.Reason
	}
	if usage := done.UsageSummary(); usage != "" {
		fmt.Fprintf(os.Stderr, "takt: %s %s (%s; %s)\n", done.ID, done.State, detail, usage)
	} else {
		fmt.Fprintf(os.Stderr, "takt: %s %s on %s in %.1fs (%s)\n",
			done.ID, done.State, done.Machine, done.EndedAt.Sub(done.StartedAt).Seconds(), detail)
	}
	if done.SizingHint != "" {
		fmt.Fprintf(os.Stderr, "takt: hint: %s\n", done.SizingHint)
	}
	if done.State != model.StateDone {
		if done.ExitCode != 0 {
			os.Exit(done.ExitCode)
		}
		os.Exit(1)
	}
}

func runWait(stateDir string, args []string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: takt wait <job-id>"))
	}
	j, err := coord.NewClient(stateDir).Wait(context.Background(), args[0])
	if err != nil {
		fatal(err)
	}
	if usage := j.UsageSummary(); usage != "" {
		fmt.Printf("%s %s exit=%d (%s) %s\n", j.ID, j.State, j.ExitCode, usage, j.Reason)
	} else {
		fmt.Printf("%s %s on %s exit=%d duration=%.1fs peak_mem=%dMB %s\n",
			j.ID, j.State, j.Machine, j.ExitCode, j.EndedAt.Sub(j.StartedAt).Seconds(), j.PeakMemMB, j.Reason)
	}
	if j.SizingHint != "" {
		fmt.Printf("takt: hint: %s\n", j.SizingHint)
	}
	if j.State != model.StateDone {
		if j.ExitCode != 0 {
			os.Exit(j.ExitCode)
		}
		os.Exit(1)
	}
}

func runLogs(stateDir string, args []string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: takt logs <job-id>"))
	}
	logs, err := coord.NewClient(stateDir).Logs(context.Background(), args[0])
	if err != nil {
		fatal(err)
	}
	fmt.Print(logs)
}

func runCancel(stateDir string, args []string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: takt cancel <job-id>"))
	}
	if err := coord.NewClient(stateDir).Cancel(context.Background(), args[0]); err != nil {
		fatal(err)
	}
	fmt.Printf("cancelled %s\n", args[0])
}

func runUnpin(stateDir string, args []string) {
	fs := flag.NewFlagSet("unpin", flag.ExitOnError)
	all := fs.Bool("all", false, "Unpin all queued jobs pinned to local whose repo is a git repository")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt unpin <job-id> | takt unpin --all")
		fmt.Fprintln(os.Stderr, "Take --here off queued job(s) and snapshot their git repo so they can run on any eligible worker.")
	}
	_ = fs.Parse(args)
	client := coord.NewClient(stateDir)
	ctx := context.Background()
	if *all {
		st, err := client.Status(ctx)
		if err != nil {
			fatal(err)
		}
		unpinned := 0
		for _, j := range st.Queued {
			hasLocal := false
			for _, f := range j.Needs.Features {
				if f == "local" {
					hasLocal = true
					break
				}
			}
			if !hasLocal {
				continue
			}
			if _, err := client.Unpin(ctx, j.ID); err != nil {
				fmt.Fprintf(os.Stderr, "skip %s: %v\n", j.ID, err)
				continue
			}
			fmt.Printf("unpinned %s (%s)\n", j.ID, j.Kind)
			unpinned++
		}
		fmt.Printf("unpinned %d queued job(s)\n", unpinned)
		return
	}
	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(2)
	}
	for _, id := range fs.Args() {
		j, err := client.Unpin(ctx, id)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("unpinned %s (%s)\n", j.ID, j.Kind)
	}
}

func runStatus(stateDir string, args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	st, err := coord.NewClient(stateDir).Status(context.Background())
	if err != nil {
		fatal(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
		return
	}
	coordVer := st.CoordinatorVersion
	if coordVer == "" {
		coordVer = "unknown/older"
	}
	fmt.Printf("Coordinator: %s  Client: %s\n", coordVer, model.BuildVersion)
	if coordVer != model.BuildVersion {
		fmt.Fprintf(os.Stderr, "takt: WARNING version skew detected (%s != %s); run `takt drain && systemctl --user restart takt.service`\n", coordVer, model.BuildVersion)
	}
	fmt.Printf("Machines (%d):\n", len(st.Machines))
	for _, m := range st.Machines {
		label := displayMachineName(m.Machine)
		state := "online"
		if !m.Online {
			if m.Asleep() {
				state = "asleep since " + m.AsleepSince.Local().Format("15:04")
			} else if m.WaitingForLogin() {
				state = "waiting for login since " + m.ShutDownAt.Local().Format("15:04")
			} else if !m.OfflineSince.IsZero() {
				state = "offline since " + m.OfflineSince.Local().Format("15:04")
			} else {
				state = "offline"
			}
		} else if time.Now().Before(m.CooldownUntil) {
			state = "cooldown"
		} else if st := m.MachineState(); st != model.StateReady {
			state = st
		}
		fmt.Printf("  %-18s %-20s cores=%d/%d  mem_res=%dMB  mem_avail=%dMB  running=%d\n",
			label, state, m.ReservedCores, m.EffectiveCores(), m.ReservedMemMB, m.MemAvailMB, m.RunningJobs)
		for _, r := range m.Readiness {
			line := "      · " + r.What + ": " + r.Detail
			if r.Fix != "" {
				line += " (fix: " + r.Fix + ")"
			}
			fmt.Println(line)
		}
	}
	fmt.Printf("\nRunning (%d), Queued (%d), Cache hits (24h): %d, Dedupe hits: %d\n",
		len(st.Running), len(st.Queued), st.CacheHits, st.DedupeHits)
	for _, q := range st.Queued {
		reason := q.WaitReason
		if reason == "" {
			reason = "waiting"
		}
		size := "auto-sized"
		if q.Needs.Cores > 0 || q.Needs.MemMB > 0 {
			size = fmt.Sprintf("%dc/%dMB", q.Needs.Cores, q.Needs.MemMB)
		}
		fmt.Printf("  queued %-24s %-16s %s  (%s)\n", q.ID, q.Kind, size, reason)
	}
	var here []model.Job
	for _, r := range st.Running {
		if r.Here {
			here = append(here, r)
		}
	}
	if len(here) > 0 {
		fmt.Printf("Here (%d): run on this machine in their checkout, never moved\n", len(here))
		for _, h := range here {
			fmt.Printf("  here   %-24s %s\n", h.ID, h.Kind)
		}
	}
	fmt.Printf("Submit-to-result (24h): median %.1fs, p90 %.1fs\n", st.MedianSubmitSec, st.P90SubmitSec)
	if len(st.WasteHours) > 0 {
		fmt.Printf("Wasted machine-hours (24h):")
		for k, v := range st.WasteHours {
			fmt.Printf(" %s=%.2fh", k, v)
		}
		fmt.Println()
	}
}

func parseMemMB(s string) int {
	s = strings.ToUpper(strings.TrimSpace(s))
	if strings.HasSuffix(s, "G") || strings.HasSuffix(s, "GB") {
		n, _ := strconv.Atoi(strings.TrimRight(s, "GB"))
		return n * 1024
	}
	n, _ := strconv.Atoi(strings.TrimRight(s, "MB"))
	return n
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "takt: %v\n", err)
	os.Exit(1)
}

func displayMachineName(m model.Machine) string {
	if m.SSHHost == "local" || m.Name == "local" {
		if m.Hostname != "" {
			return m.Hostname + " (local)"
		}
		return "local"
	}
	return m.Name
}

// detectRequester identifies the requesting agent/session from env vars and parent processes.
func detectRequester() string {
	agent := ""
	switch {
	case os.Getenv("CLAUDECODE") != "" || os.Getenv("CLAUDE_CODE") != "" || os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "":
		agent = "Claude Code"
	case os.Getenv("CODEX_CI") != "" || os.Getenv("CODEX_SESSION") != "" || os.Getenv("CODEX_SANDBOX") != "":
		agent = "Codex"
	case os.Getenv("ANTIGRAVITY_SESSION") != "" || os.Getenv("ANTIGRAVITY_AGENT") != "" || os.Getenv("GEMINI_CLI") != "":
		agent = "Antigravity"
	}
	// Walk ancestor processes on Linux if env didn't identify the agent.
	if agent == "" && runtime.GOOS == "linux" {
		pid := os.Getppid()
		for depth := 0; depth < 8 && pid > 1; depth++ {
			if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
				comm := strings.ToLower(strings.TrimSpace(string(b)))
				switch {
				case strings.Contains(comm, "claude"):
					agent = "Claude Code"
				case strings.Contains(comm, "codex"):
					agent = "Codex"
				case strings.Contains(comm, "antigravity") || strings.Contains(comm, "agy"):
					agent = "Antigravity"
				case strings.Contains(comm, "cursor"):
					agent = "Cursor"
				}
				if agent != "" {
					break
				}
			}
			// Read ppid from /proc/<pid>/stat
			if sb, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
				s := string(sb)
				if idx := strings.LastIndex(s, ")"); idx > 0 && idx+2 < len(s) {
					fields := strings.Fields(s[idx+2:])
					if len(fields) >= 2 {
						if next, err := strconv.Atoi(fields[1]); err == nil && next > 1 && next != pid {
							pid = next
							continue
						}
					}
				}
			}
			break
		}
	}
	if agent == "" {
		if u := os.Getenv("USER"); u != "" {
			agent = u
		} else {
			agent = "cli"
		}
	}
	pane := os.Getenv("HERDR_PANE_TITLE")
	if pane == "" {
		pane = os.Getenv("HERDR_PANE_ID")
	}
	if pane != "" {
		return fmt.Sprintf("%s (%s)", agent, pane)
	}
	return agent
}

// joinCommandArgs preserves argv boundaries when multiple arguments are passed after `--`
// (e.g. `takt run -- bash -lc "cd /foo && test"`), while keeping a single string argument
// as a shell command (`takt run -- 'echo a && echo b'`).
func joinCommandArgs(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// resolveEnvFlags turns repeatable --env NAME or --env NAME=VALUE flags into K=V pairs.
// Never forwards the whole environment; unset bare NAMEs are omitted.
func resolveEnvFlags(specs []string) []string {
	if len(specs) == 0 {
		return nil
	}
	var out []string
	for _, spec := range specs {
		if strings.Contains(spec, "=") {
			out = append(out, spec)
		} else if val, ok := os.LookupEnv(spec); ok {
			out = append(out, spec+"="+val)
		}
	}
	return out
}

type stringListFlag []string

func (s *stringListFlag) String() string { return strings.Join(*s, ",") }
func (s *stringListFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runPull(stateDir string, args []string) {
	if len(args) < 1 {
		fatal(fmt.Errorf("usage: takt pull <job-id>"))
	}
	client := coord.NewClient(stateDir)
	j, err := client.GetJob(context.Background(), args[0])
	if err != nil {
		fatal(err)
	}
	if j.ResultCommit == "" || j.ResultRef == "" || j.RepoID == "" {
		fatal(fmt.Errorf("job %s has no code result commit", j.ID))
	}
	cwd, _ := os.Getwd()
	repoRoot, err := gitship.RepoRoot(cwd)
	if err != nil {
		fatal(err)
	}
	sd := stateDir
	if sd == "" {
		sd = coord.DefaultStateDir()
	}
	bareRepo := filepath.Join(sd, "repos", j.RepoID+".git")
	if err := gitship.PullResult(repoRoot, bareRepo, j.ResultRef); err != nil {
		fatal(err)
	}
	fmt.Printf("Pulled code result %s from job %s into %s\n", j.ResultCommit[:9], j.ID, repoRoot)
}

func runSkill(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: takt skill <install [--agents claude,codex,cursor,all]|print>"))
	}
	switch args[0] {
	case "print":
		fmt.Print(install.EmbeddedSkillMarkdown)
	case "install":
		fs := flag.NewFlagSet("skill install", flag.ExitOnError)
		agents := fs.String("agents", "all", "Comma-separated agents: claude, codex, cursor, agents, or all")
		_ = fs.Parse(args[1:])
		written, err := install.InstallSkill("", []string{*agents})
		if err != nil {
			fatal(err)
		}
		for _, p := range written {
			fmt.Printf("Installed Takt skill: %s\n", p)
		}
	default:
		fatal(fmt.Errorf("unknown skill subcommand %q (use install or print)", args[0]))
	}
}

func runMachineSet(stateDir string, args []string) {
	if len(args) < 2 || args[0] != "set" {
		fatal(fmt.Errorf("usage: takt machine set <machine> --auto-sleep on|off"))
	}
	name := args[1]
	fs := flag.NewFlagSet("machine set", flag.ExitOnError)
	auto := fs.String("auto-sleep", "", "on or off: sleep it when idle for 30 minutes, wake it when queued work needs it")
	_ = fs.Parse(args[2:])
	if *auto != "on" && *auto != "off" {
		fatal(fmt.Errorf("--auto-sleep takes on or off"))
	}
	if err := coord.NewClient(stateDir).SetAutoSleep(context.Background(), name, *auto == "on"); err != nil {
		fatal(err)
	}
	fmt.Printf("takt: auto-sleep %s for %s\n", *auto, name)
}
