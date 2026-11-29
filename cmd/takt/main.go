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
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	mcpserver "takt.now/takt/internal/mcp"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/secrets"
	taktssh "takt.now/takt/internal/ssh"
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
		runAdd(stateDir, args)
	case "machines":
		runMachines(stateDir)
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
  takt unpin <job-id|--all>     Drop --feature local from queued job(s) and ship to any worker
  takt status [--json]          Show fleet status, latency, and wasted machine-hours
  takt mcp                      Run the stdio MCP server
  takt worker <probe|exec|...>  Worker subcommands invoked over SSH`)
}

func runServe(stateDir string, args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	defaultWeb := coord.DefaultWebAddr
	if envWeb, ok := os.LookupEnv("TAKT_WEB_ADDR"); ok {
		defaultWeb = envWeb
	}
	webAddr := fs.String("web", defaultWeb, "Address for local live SSE dashboard (empty to disable; e.g. 0.0.0.0:7742 to share)")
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
		fmt.Fprintln(os.Stderr, "Create a starter takt.toml at the root of this git repository (detects Cargo, Nix, Go, Ruby, Node, Python).")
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
	p, created, summary, err := config.InitProject(root)
	if err != nil {
		fatal(err)
	}
	if !created {
		fmt.Printf("%s already exists\n", p)
		return
	}
	fmt.Printf("Created %s (%s)\n", p, summary)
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

func runAdd(stateDir string, args []string) {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	name := fs.String("name", "", "Machine name (defaults to host)")
	binDir := fs.String("bin-dir", "", "Directory with cross-compiled takt-<os>-<arch> binaries")
	denyFeats := fs.String("deny-features", "", "Comma-separated features this machine refuses (e.g. browser)")
	maxCores := fs.Int("max-cores", 0, "Cap cores used on this machine")
	minPrio := fs.String("min-priority", "", "Minimum priority class accepted (P0, P1, P2, P3; aliases: ship, check, explore, idle)")
	noDeploy := fs.Bool("no-deploy", false, "Skip copying the takt binary")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fatal(fmt.Errorf("usage: takt add <ssh-host> [--name NAME] [--bin-dir DIR]"))
	}
	host := fs.Arg(0)
	if *name == "" {
		*name = strings.Split(host, ".")[0]
		if at := strings.LastIndex(*name, "@"); at >= 0 {
			*name = (*name)[at+1:]
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var m model.Machine
	var err error
	if host == "local" {
		m = worker.Probe(*name, "local")
	} else {
		if _, _, kerr := taktssh.EnsureKey(""); kerr != nil {
			fatal(fmt.Errorf("ensure takt ssh key: %w", kerr))
		}
		pool := taktssh.NewPool("")
		defer pool.Close()

		// Verify Takt's key works; if rejected, install ~/.ssh/takt_ed25519.pub once via system ssh.
		goos, goarch, osErr := pool.RemoteOSArch(ctx, host)
		if osErr != nil && taktssh.IsAuthError(osErr) {
			fmt.Printf("Installing Takt SSH key on %s via system ssh...\n", host)
			if ierr := taktssh.InstallKey(ctx, "", host); ierr != nil {
				fatal(ierr)
			}
			goos, goarch, osErr = pool.RemoteOSArch(ctx, host)
		}
		if !*noDeploy {
			if osErr != nil {
				fatal(fmt.Errorf("detect remote OS/arch on %s: %w", host, osErr))
			}
			binPath := findBinary(*binDir, goos, goarch)
			if binPath == "" {
				fatal(fmt.Errorf("no binary found for %s/%s (build with GOOS=%s GOARCH=%s or pass --bin-dir)", goos, goarch, goos, goarch))
			}
			fmt.Printf("Deploying %s (%s/%s) to %s...\n", filepath.Base(binPath), goos, goarch, host)
			if err := pool.DeployBinary(ctx, host, binPath); err != nil {
				fatal(err)
			}
		}
		m, err = pool.Probe(ctx, *name, host)
		if err != nil {
			fatal(err)
		}
	}

	if *denyFeats != "" {
		for _, f := range strings.Split(*denyFeats, ",") {
			if f = strings.TrimSpace(f); f != "" {
				m.Constraints.DenyFeatures = append(m.Constraints.DenyFeatures, f)
			}
		}
	}
	if *maxCores > 0 {
		m.Constraints.MaxCores = *maxCores
	}
	if *minPrio != "" {
		p, err := model.ParsePriority(*minPrio)
		if err != nil {
			fatal(err)
		}
		m.Constraints.MinPriority = p
	}

	client := coord.NewClient(stateDir)
	if err := client.AddMachine(ctx, m); err != nil {
		fatal(err)
	}
	fmt.Printf("Added %s (%s/%s, %d cores, %d MB RAM, %d MB avail, features: %s)\n",
		m.Name, m.OS, m.Arch, m.Cores, m.MemTotalMB, m.MemAvailMB, strings.Join(m.Features, ","))
	protectAfterAdd(m)
	doctorAfterAdd(m)
}

func findBinary(binDir, goos, goarch string) string {
	candidates := []string{}
	if binDir != "" {
		candidates = append(candidates, filepath.Join(binDir, fmt.Sprintf("takt-%s-%s", goos, goarch)))
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates, filepath.Join(dir, fmt.Sprintf("takt-%s-%s", goos, goarch)))
		if goos == runtime.GOOS && goarch == runtime.GOARCH {
			candidates = append(candidates, exe)
		}
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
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
			if !m.OfflineSince.IsZero() {
				state = "offline since " + m.OfflineSince.Local().Format("15:04")
			} else {
				state = "offline"
			}
		} else if time.Now().Before(m.CooldownUntil) {
			state = "cooldown"
		}
		fmt.Printf("%-18s %-20s %s/%-6s %2d cores  %5d/%5d MB avail  features=%s\n",
			label, state, m.OS, m.Arch, m.EffectiveCores(), m.MemAvailMB, m.MemTotalMB, strings.Join(m.Features, ","))
	}
}

func runSubmit(stateDir string, args []string, block bool) {
	fs := flag.NewFlagSet("submit", flag.ExitOnError)
	prioStr := fs.String("priority", "P1", "Priority class: P0 (urgent/ship), P1 (check, default), P2 (explore), P3 (idle)")
	cores := fs.Int("cores", 0, "CPU cores needed (omit to auto-size from history, default 1)")
	mem := fs.String("mem", "", "RAM needed (e.g. 512M, 4G; omit to auto-size from history, default 512M)")
	gpuMem := fs.Int("gpu-mem", 0, "GPU VRAM needed in MB")
	features := fs.String("feature", "", "Comma-separated required features")
	exclusive := fs.Bool("exclusive", false, "Require machine to be idle")
	kind := fs.String("kind", "", "Job kind/name for history and dashboard")
	jobName := fs.String("name", "", "Job name (alias of --kind)")
	cwd := fs.String("cwd", "", "Working directory (defaults to current dir)")
	groupID := fs.String("group", "", "Group ID")
	failFast := fs.Bool("fail-fast", false, "Cancel group siblings on failure")
	supersede := fs.String("supersede", "", "Supersede key")
	noCache := fs.Bool("no-cache", false, "Bypass pass cache and dedupe")
	timeoutSec := fs.Int("timeout", 3600, "Timeout in seconds")
	forceLocal := fs.Bool("local", false, "Run locally even if takt.toml is present")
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
	hasLocalFeature := *forceLocal
	pinSource := ""
	if *features != "" {
		for _, f := range strings.Split(*features, ",") {
			if f = strings.TrimSpace(f); f != "" {
				featList = append(featList, f)
				if f == "local" {
					hasLocalFeature = true
				}
			}
		}
		if len(featList) > 0 {
			pinSource = "--feature " + strings.Join(featList, ",") + ", set by the submitter"
		}
	} else if *forceLocal {
		pinSource = "--local, set by the submitter"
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
		Project:      project,
		RequestedBy:  detectRequester(),
		Priority:     prio,
		GroupID:      *groupID,
		FailFast:     *failFast,
		SupersedeKey: *supersede,
		NoCache:      *noCache,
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

	// Ship ANY git repo to any eligible worker (takt.toml is optional; [prepare] and [secrets]
	// are applied when takt.toml exists). Auto-detect required tools from the command too.
	client := coord.NewClient(stateDir)
	if !hasLocalFeature {
		repoRoot, rerr := gitship.RepoRoot(*cwd)
		cfg, cfgRoot, cfgErr := config.FindAndLoad(*cwd)
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "takt: warning: failed to parse takt.toml: %v\n", cfgErr)
		}
		if rerr != nil || repoRoot == "" {
			if cfgErr == nil && cfgRoot != "" {
				repoRoot = cfgRoot
			}
		}
		if repoRoot != "" {
			if snapSHA, snapErr := gitship.SnapshotCommit(repoRoot); snapErr == nil {
				repoID := gitship.RepoID(repoRoot)
				sd := stateDir
				if sd == "" {
					sd = coord.DefaultStateDir()
				}
				bareRepo := filepath.Join(sd, "repos", repoID+".git")
				snapRef := fmt.Sprintf("refs/takt/snap-%d", time.Now().UnixNano())
				if pushErr := gitship.PushSnapshot(repoRoot, bareRepo, snapRef, snapSHA); pushErr != nil {
					fatal(fmt.Errorf("ship git snapshot: %w", pushErr))
				}
				jobReq.GitRepo = repoRoot
				jobReq.RepoID = repoID
				jobReq.SnapshotRef = snapRef
				jobReq.ResultRef = snapRef + "-result"
				jobReq.GitCommit = snapSHA
				if rel, relErr := filepath.Rel(repoRoot, *cwd); relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
					jobReq.WorkSubdir = rel
				}
				if cfgErr == nil && cfg != nil {
					jobReq.PrepareCmd = cfg.Prepare.Command
					jobReq.EnvHash, _ = cfg.PrepareInputsHash(repoRoot)
					if len(cfg.Requires) > 0 {
						jobReq.Needs.RequiredTools = append(jobReq.Needs.RequiredTools, cfg.Requires...)
					}
					if plainSecrets, secErr := cfg.ResolveSecrets(repoRoot); secErr == nil && len(plainSecrets) > 0 {
						names := make([]string, 0, len(plainSecrets))
						for k := range plainSecrets {
							names = append(names, k)
						}
						sort.Strings(names)
						jobReq.SecretNames = names
						if machines, mErr := client.Machines(context.Background()); mErr == nil {
							sealed := map[string]string{}
							for _, m := range machines {
								if m.PubKey != "" {
									if ct, sErr := secrets.Seal(m.PubKey, plainSecrets); sErr == nil && ct != "" {
										sealed[m.Name] = ct
									}
								}
							}
							jobReq.SealedSecrets = sealed
						}
					}
				}
			}
		}
		for _, tool := range detectToolsFromCommand(commandStr) {
			seen := false
			for _, have := range jobReq.Needs.RequiredTools {
				if have == tool {
					seen = true
					break
				}
			}
			if !seen {
				jobReq.Needs.RequiredTools = append(jobReq.Needs.RequiredTools, tool)
			}
		}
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
		fmt.Fprintln(os.Stderr, "Remove --feature local from queued job(s) and snapshot their git repo so they can run on any eligible worker.")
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
			if !m.OfflineSince.IsZero() {
				state = "offline since " + m.OfflineSince.Local().Format("15:04")
			} else {
				state = "offline"
			}
		} else if time.Now().Before(m.CooldownUntil) {
			state = "cooldown"
		}
		fmt.Printf("  %-18s %-20s cores=%d/%d  mem_res=%dMB  mem_avail=%dMB  running=%d\n",
			label, state, m.ReservedCores, m.EffectiveCores(), m.ReservedMemMB, m.MemAvailMB, m.RunningJobs)
	}
	fmt.Printf("\nRunning (%d), Queued (%d), Cache hits (24h): %d, Dedupe hits: %d\n",
		len(st.Running), len(st.Queued), st.CacheHits, st.DedupeHits)
	for _, q := range st.Queued {
		reason := q.WaitReason
		if reason == "" {
			reason = "waiting"
		}
		fmt.Printf("  queued %-24s %-16s %dc/%dMB  (%s)\n", q.ID, q.Kind, q.Needs.Cores, q.Needs.MemMB, reason)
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

func detectToolsFromCommand(cmd string) []string {
	tokens := strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ';' || r == '&' || r == '|' || r == '\'' || r == '"' || r == '(' || r == ')'
	})
	toolMap := map[string]string{
		"cargo":      "cargo",
		"rustc":      "cargo",
		"nix":        "nix",
		"nix-build":  "nix",
		"nix-shell":  "nix",
		"go":         "go",
		"node":       "node",
		"npm":        "node",
		"npx":        "node",
		"pnpm":       "node",
		"bun":        "node",
		"ruby":       "ruby",
		"bundle":     "ruby",
		"rails":      "ruby",
		"python3":    "python3",
		"pytest":     "python3",
		"uv":         "uv",
		"gradle":     "gradle",
		"xcodebuild": "xcodebuild",
	}
	seen := map[string]bool{}
	var out []string
	for _, tok := range tokens {
		base := filepath.Base(tok)
		if tool, ok := toolMap[base]; ok && !seen[tool] {
			seen[tool] = true
			out = append(out, tool)
		}
	}
	return out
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
