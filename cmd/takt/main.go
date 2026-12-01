package main

import (
	"context"
	"encoding/json"
	"errors"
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
	coord.UseForWindowsImages(stateDir)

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
	case "capabilities":
		runCapabilities(stateDir, args)
	case "join-command":
		windowsOnly := len(args) == 1 && args[0] == "--windows"
		if len(args) > 0 && !windowsOnly {
			fatal(fmt.Errorf("usage: takt join-command [--windows]"))
		}
		lines, hosts, err := coord.NewClient(stateDir).JoinCommand(context.Background())
		if err != nil {
			fatal(err)
		}
		if windowsOnly {
			// Only the line on stdout, so it can be passed on as it is.
			if lines.PowerShell == "" {
				fatal(fmt.Errorf("this coordinator has no Windows join line yet (update it)"))
			}
			fmt.Fprintln(os.Stderr, "Run this in PowerShell on the Windows machine (from cmd or over SSH: powershell -NoProfile -Command \"<line>\"); add -Name <name> at its end to choose its name. The token works once.")
			fmt.Println(lines.PowerShell)
			return
		}
		fmt.Println("Run this on a Linux or macOS machine to join it (or: ssh <host> '<line>'). The token works once.")
		fmt.Println()
		fmt.Println(lines.Sh)
		if lines.PowerShell != "" {
			fmt.Println()
			fmt.Println("Or on a Windows machine, in PowerShell (from cmd or over SSH: powershell -NoProfile -Command \"<line>\"), with the same token. Add -Name <name> at its end to choose the machine's name:")
			fmt.Println()
			fmt.Println(lines.PowerShell)
		}
		if len(hosts) > 1 {
			fmt.Println()
			fmt.Printf("If %s doesn't reach this machine from there, replace it with %s. The worker tries every address.\n", hosts[0], strings.Join(hosts[1:], " or "))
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
	case "stop-using", "use-again", "pause", "resume":
		// pause and resume are the names these had first.
		if len(args) > 1 {
			fatal(fmt.Errorf("usage: takt %s [machine] (no machine: this one, on a joined machine)", sub))
		}
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		runPause(stateDir, name, sub == "stop-using" || sub == "pause")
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
		fatal(fmt.Errorf("takt unpin is gone: a --here job stays on this machine; cancel it and submit it again without --here"))
	case "pull":
		fatal(fmt.Errorf("takt pull is gone: jobs bring files back with --artifact"))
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
		fmt.Println("takt doctor is gone: jobs run in their project's image, which brings its own tools")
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
	case mcpserver.SubmitCommand:
		// Not for people: a takt mcp server started before an update hands
		// its submits to the takt installed now.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := mcpserver.SubmitFromStdin(ctx, stateDir, os.Stdin, os.Stdout); err != nil {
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
	fmt.Println(`takt: GitHub CI for your own machines

Set up:
  takt setup                    Run the coordinator on this machine and install the agent skill
  takt join-command [--windows] Print the line that joins another machine as a worker (Linux, macOS, Windows)
  takt init                     Say how Takt runs this repository; write a takt.yml stub

Run jobs:
  takt run [flags] -- <cmd>     Submit a job, wait for it, print its log, exit with its code
  takt run [flags] <job>        Run a job named in the project's takt.yml
  takt submit [flags] -- <cmd>  Submit a job and print its ID at once (or: takt submit <job>)
  takt wait <job-id>            Block until a job finishes
  takt logs <job-id>            Print a job's log
  takt cancel <job-id>          Cancel a queued or running job
  takt status [--json]          Show the fleet, the queue, latency and wasted machine-hours

Machines:
  takt machines                 List machines, their state and what they still need
  takt capabilities [--json]    What jobs can ask for: which machines run it now, which could after
                                a change (and the command), and why none can
  takt remove <machine>         Remove a machine; its worker uninstalls itself
  takt sleep|wake <machine>     Put a machine to sleep, or wake it with a magic packet
  takt stop-using [machine]     Run nothing on a machine: its running jobs go back to the queue and run
                                elsewhere; no machine: this one, on a joined machine (alias: takt pause)
  takt use-again [machine]      Run jobs on a stopped machine again (alias: takt resume)
  takt machine set <m> --auto-sleep on|off   Sleep it when idle, wake it when work needs it
  takt machine set <m> --paused on|off       The same as takt stop-using|use-again <m>
  takt machine set <m> --interactive on|off  Someone is using this machine: keep 2 cores (1 on 4 or
                                             fewer) and 4 GB free, run jobs at the lowest priority
                                             (on by default for laptops)
  takt machine setup-interactive  Once per Linux machine, as root: container jobs yield in Interactive too
  takt machine check <m>        Read its power settings again now (after a fix), and say if it can auto-sleep
  takt drain                    Stop starting jobs and wait for running ones (before a restart)

Agents:
  takt protect --self           Protect the calling agent session from runaway jobs (Linux)
  takt agent [flags] -- <cmd>   Start an agent session in its own protected scope
  takt skill install|print      Install or print the version-matched Takt skill
  takt mcp                      Run the stdio MCP server

Services:
  takt serve                    Run the coordinator in the foreground (takt setup installs it)
  takt worker                   The worker service (takt join-command sets it up)

Run takt <command> -h for a command's flags.`)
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
	go c.KeepLocalWindowsImage(ctx) // this machine's Windows image, when it can run Windows VMs
	go c.KeepDisksTidy(ctx)         // this machine's disks, and the registry's garbage, hourly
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
		fmt.Fprintln(os.Stderr, "Say how Takt runs this repository: in its devcontainer or Dockerfile, and write a commented takt.yml when there is none.")
		fmt.Fprintln(os.Stderr, "To set up this machine as the coordinator (service, takt protect slices, skills), run: takt setup")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	target := *dir
	if target == "" {
		target, _ = os.Getwd()
	}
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
}

func runMachineSetup(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt setup")
		fmt.Fprintln(os.Stderr, "Set up this machine as the coordinator: the coordinator service, the takt protect slices (Linux), and the agent skills.")
		fmt.Fprintln(os.Stderr, "Other machines join with the line takt join-command prints.")
	}
	_ = fs.Parse(args)
	exe, _ := os.Executable()
	if err := install.Init(exe); err != nil {
		fatal(err)
	}
	if hint := worker.ContainersSetupHint(); hint != "" {
		fmt.Println(hint)
	}
}

func runMachines(stateDir string) {
	ms, err := coord.NewClient(stateDir).Machines(context.Background())
	if err != nil {
		fatal(err)
	}
	for _, m := range ms {
		label := displayMachineName(m)
		state := machineStateLine(m)
		desk := ""
		if m.InteractiveMode() {
			desk = "  interactive"
		}
		fmt.Printf("%-18s %-20s %s/%-6s %2d cores  %5d/%5d MB avail%s  features=%s\n",
			label, state, m.OS, m.Arch, m.EffectiveCores(), m.MemAvailMB, m.MemTotalMB, desk, strings.Join(m.Features, ","))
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
	cores := fs.Int("cores", 0, "CPU cores needed; omit to auto-size from history, 1 for a new kind")
	mem := fs.String("mem", "", "RAM needed (e.g. 512M, 4G); omit to auto-size from history, 2G for a new kind")
	gpuMem := fs.Int("gpu-mem", 0, "GPU VRAM needed in MB")
	features := fs.String("feature", "", "What the job needs, comma-separated, never a machine: darwin (macOS VM), windows (a Windows machine or VM), xcode, ios-simulator, arm64, amd64, or a GPU capability: cuda, nvenc, vaapi, vulkan, opengl, rocm, metal. Leave it out by default")
	here := fs.Bool("here", false, "Run on this machine, in the working directory as it is: only for this machine's running services (a dev server you look at, the local database, a browser against the local app) or attached devices")
	exclusive := fs.Bool("exclusive", false, "Require machine to be idle")
	kind := fs.String("kind", "", "Job kind/name for history and dashboard")
	jobName := fs.String("name", "", "Job name (alias of --kind)")
	cwd := fs.String("cwd", "", "Working directory (defaults to current dir)")
	groupID := fs.String("group", "", "Group ID")
	failFast := fs.Bool("fail-fast", false, "Cancel group siblings on failure")
	supersede := fs.String("supersede", "", "Supersede key")
	noCache := fs.Bool("no-cache", false, "Never attach to an identical job already running")
	canary := fs.String("canary", "", "Run with this staged takt build (deploy canary; implies --no-cache)")
	timeoutSec := fs.Int("timeout", 3600, "Timeout in seconds")
	forceLocal := fs.Bool("local", false, "Old spelling of --here")
	// Takt's own tools (the deploy canary) run a job on one machine on
	// purpose; agents never see this, and place by needs instead.
	var pinMachine *string
	if os.Getenv("TAKT_OPERATOR") == "1" {
		pinMachine = fs.String("machine", "", "Operator only: run on this machine (Takt's own canary)")
	}
	// Old flags: --host is accepted so scripts that pass it keep working;
	// --after and --input stop with a note.
	hostMode := fs.Bool("host", false, "Gone: jobs run in the project's container (or use --here)")
	afterJob := fs.String("after", "", "Gone: result commits are gone; submit the next job when this one is done")
	var inputs, artifacts, envSpecs stringListFlag
	fs.Var(&envSpecs, "env", "Forward plain env var NAME or NAME=VALUE to the job (repeatable; secrets stay in [secrets])")
	fs.Var(&inputs, "input", "Gone: put the file in your checkout (untracked files ship), or use --here")
	fs.Var(&artifacts, "artifact", "Output artifact path or glob to copy back (repeatable)")
	_ = fs.Parse(args)
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	cmdParts := fs.Args()
	if *cwd == "" {
		*cwd, _ = os.Getwd()
	} else {
		if st, err := os.Stat(*cwd); err != nil || !st.IsDir() {
			fatal(fmt.Errorf("working directory does not exist: %s", *cwd))
		}
	}
	named, err := namedJob(*cwd, args, cmdParts)
	if err != nil {
		fatal(err)
	}
	if len(cmdParts) == 0 {
		fatal(fmt.Errorf("missing command after --%s", jobsHint(*cwd)))
	}
	if named != nil && !setFlags["priority"] && named.Priority != "" {
		*prioStr = named.Priority
	}
	prio, err := model.ParsePriority(*prioStr)
	if err != nil {
		fatal(err)
	}
	var featList []string
	hasLocalFeature := *here || *forceLocal
	if *forceLocal {
		fmt.Fprintln(os.Stderr, "takt: --local is now --here")
	}
	if *hostMode {
		fmt.Fprintln(os.Stderr, "takt: --host is gone and ignored: jobs run in the project's container (use --here for this machine's own services)")
	}
	// --after and --input are gone, and nothing calls them; ignoring them
	// would run a chained job too early or without its file, so say why.
	if *afterJob != "" {
		fatal(fmt.Errorf("--after is gone with result commits: wait for the earlier job (takt wait), then submit this one"))
	}
	if len(inputs) > 0 {
		fatal(fmt.Errorf("--input is gone: put the file in your checkout (untracked files ship, gitignored ones do not), or use --here"))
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
	operatorPin := ""
	if pinMachine != nil && *pinMachine != "" {
		operatorPin = *pinMachine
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
		Artifacts:    artifacts,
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
	if named != nil {
		// takt run <name>: the takt.yml job, with any flags given winning.
		jobReq.Command = ""
		if !setFlags["timeout"] {
			jobReq.TimeoutSec = 0
		}
		named.Apply(&jobReq)
		if jobReq.TimeoutSec == 0 {
			jobReq.TimeoutSec = *timeoutSec
		}
	}
	// The plain gpu (a flag or takt.yml's runs-on) still means cuda; say so once.
	var aliased bool
	if jobReq.Needs.Features, aliased = model.CanonicalFeatures(jobReq.Needs.Features); aliased {
		fmt.Fprintln(os.Stderr, model.GPUAliasNote)
	}

	// Ship the git repo to any eligible worker, to run in the project's own
	// container (its Dockerfile, devcontainer or takt.yml image) or a macOS VM.
	client := coord.NewClient(stateDir)
	if !jobReq.Here {
		machines, _ := client.Machines(context.Background())
		sealed, shipErr := coord.ShipProject(context.Background(), client, machines, &jobReq)
		if shipErr != nil && !(block && coord.Unreachable(shipErr)) {
			fatal(shipErr) // an unreachable coordinator falls back below
		}
		jobReq.SealedSecrets = sealed
	}

	j, err := client.Submit(context.Background(), jobReq)
	if err != nil {
		if block && !errors.Is(err, coord.ErrNotJoined) {
			// Instant fallback: if the coordinator is unreachable, run locally under a
			// native systemd scope with the same memory cap and say so.
			memMB := jobReq.Needs.MemMB
			fmt.Fprintf(os.Stderr, "takt: coordinator unreachable (%v); running locally under native limits (mem=%dMB)\n", err, memMB)
			res := worker.Exec(context.Background(), worker.ExecRequest{
				JobID:      fmt.Sprintf("local-%d", time.Now().Unix()),
				Command:    jobReq.Command,
				WorkDir:    *cwd,
				Env:        jobReq.Env,
				Cores:      jobReq.Needs.Cores,
				MemMB:      memMB,
				Priority:   prio,
				TimeoutSec: jobReq.TimeoutSec,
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
	detail := fmt.Sprintf("exit %d", done.ExitCode)
	if done.State != model.StateDone && done.Reason != "" && done.Reason != detail {
		detail = done.Reason
	}
	if usage := done.UsageSummary(); usage != "" {
		fmt.Fprintf(os.Stderr, "takt: %s %s (%s; %s)\n", done.ID, done.State, detail, usage)
	} else {
		fmt.Fprintf(os.Stderr, "takt: %s %s on %s in %.1fs (%s)\n",
			done.ID, done.State, done.Where(), ranSeconds(done), detail)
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

// ranSeconds is how long j ran, 0 when it never started (it failed before
// it ran, or ended attached to a job that did).
func ranSeconds(j model.Job) float64 {
	if j.StartedAt.IsZero() || j.EndedAt.Before(j.StartedAt) {
		return 0
	}
	return j.EndedAt.Sub(j.StartedAt).Seconds()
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
			j.ID, j.State, j.Where(), j.ExitCode, ranSeconds(j), j.PeakMemMB, j.Reason)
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
		state := machineStateLine(m.Machine)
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
	fmt.Printf("\nRunning (%d), Queued (%d), Dedupe hits (24h): %d\n",
		len(st.Running), len(st.Queued), st.DedupeHits)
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

// namedJob resolves `takt run <name>` to the takt.yml job of that name.
// Only a single word with no `--` before it can name a job, and only one
// the project's takt.yml defines: anything else runs as a command, exactly
// as it always has, so `takt run make` still runs make.
func namedJob(cwd string, args, rest []string) (*config.Job, error) {
	if len(rest) != 1 || !config.IsJobName(rest[0]) {
		return nil, nil
	}
	if i := len(args) - len(rest) - 1; i >= 0 && args[i] == "--" {
		return nil, nil
	}
	cfg, _, err := config.FindAndLoad(cwd)
	if err != nil {
		// A broken takt.yml stops `takt run test` here rather than running a
		// command called test; a broken takt.toml is warned about at submit.
		if strings.HasPrefix(err.Error(), "takt.y") {
			return nil, err
		}
		return nil, nil
	}
	if j, ok := cfg.Job(rest[0]); ok {
		return &j, nil
	}
	if names := cfg.JobNames(); len(names) > 0 {
		fmt.Fprintf(os.Stderr, "takt: %s is not a job in takt.yml (%s), so it runs as a command\n", rest[0], strings.Join(names, ", "))
	}
	return nil, nil
}

// jobsHint names the takt.yml jobs for a usage error, when there are any.
func jobsHint(cwd string) string {
	cfg, _, _ := config.FindAndLoad(cwd)
	if names := cfg.JobNames(); len(names) > 0 {
		return " (or name a takt.yml job: " + strings.Join(names, ", ") + ")"
	}
	return ""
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
	// TAKT_SESSION names the session among several of the same agent (a
	// terminal pane or tab, a worktree); set it in whatever starts them.
	if pane := os.Getenv("TAKT_SESSION"); pane != "" {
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

// runCapabilities prints what the fleet can run, for people or (--json)
// for scripts and agents.
func runCapabilities(stateDir string, args []string) {
	fs := flag.NewFlagSet("capabilities", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "Print JSON, as the MCP capabilities tool returns it")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fatal(errors.New("usage: takt capabilities [--json]"))
	}
	caps, err := coord.NewClient(stateDir).Capabilities(context.Background())
	if err != nil {
		fatal(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(caps)
		return
	}
	fmt.Print(coord.FormatCapabilities(caps))
}

func runMachineSet(stateDir string, args []string) {
	// setup-desktop and --desktop are the names from before Interactive.
	if len(args) >= 1 && (args[0] == "setup-interactive" || args[0] == "setup-desktop") {
		os.Exit(worker.RunSetupInteractive(args[1:]))
	}
	if len(args) == 2 && args[0] == "check" {
		ms, err := coord.NewClient(stateDir).CheckAgain(context.Background(), args[1])
		if err != nil {
			fatal(err)
		}
		if ms.SleepWhyNot != "" {
			fmt.Printf("takt: %s can't auto-sleep: %s\n", displayMachineName(ms.Machine), ms.SleepWhyNot)
			return
		}
		fmt.Printf("takt: %s can auto-sleep\n", displayMachineName(ms.Machine))
		return
	}
	const setUsage = "usage: takt machine set <machine> --auto-sleep on|off | --interactive on|off | --jobs on|off | --windows on|off | --macos on|off | --linux-vm on|off"
	if len(args) < 2 || args[0] != "set" {
		fatal(errors.New(setUsage))
	}
	name := args[1]
	fs := flag.NewFlagSet("machine set", flag.ExitOnError)
	auto := fs.String("auto-sleep", "", "on or off: sleep it when idle for 30 minutes, wake it when queued work needs it")
	jobs := fs.String("jobs", "", "on or off: run jobs here, or run nothing here (its running jobs go back to the queue); the same as use-again and stop-using")
	paused := fs.String("paused", "", "on or off: the opposite of --jobs")
	interactive := fs.String("interactive", "", "on or off: someone is using this machine, so Takt keeps 2 cores (1 on 4 or fewer) and 4 GB free and runs jobs at the lowest priority")
	windows := fs.String("windows", "", "on or off: run Windows jobs here in VMs (x86_64: Linux with KVM, or Windows with QEMU and the Windows Hypervisor Platform; off by default). Off stops its image build and deletes its Windows image")
	macos := fs.String("macos", "", "on or off: run macOS jobs here in VMs (a Mac; on by default)")
	linuxVM := fs.String("linux-vm", "", "on or off: run container jobs in this machine's Linux VM (a Mac, on by default; Windows in a WSL 2 distro of Takt's own, off by default)")
	desktop := fs.String("desktop", "", "")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, setUsage)
		fs.VisitAll(func(f *flag.Flag) {
			if f.Name != "desktop" {
				fmt.Fprintf(os.Stderr, "  --%s\n    \t%s\n", f.Name, f.Usage)
			}
		})
	}
	_ = fs.Parse(args[2:])
	if *interactive == "" {
		interactive = desktop
	}
	if *jobs != "" && *paused == "" {
		*paused = map[string]string{"on": "off", "off": "on"}[*jobs]
		if *paused == "" {
			fatal(errors.New("--jobs takes on or off"))
		}
	}
	caps := []struct{ flag, key, label, v string }{
		{"--windows", "windows_vms", "Windows VMs", *windows},
		{"--macos", "macos_vms", "macOS VMs", *macos},
		{"--linux-vm", "linux_vm", "the Linux VM for containers", *linuxVM},
	}
	vals := map[string]string{"--auto-sleep": *auto, "--paused": *paused, "--interactive": *interactive}
	for _, c := range caps {
		vals[c.flag] = c.v
	}
	set := false
	for flagName, v := range vals {
		if v != "" && v != "on" && v != "off" {
			fatal(fmt.Errorf("%s takes on or off", flagName))
		}
		set = set || v != ""
	}
	if !set {
		fatal(errors.New(setUsage))
	}
	if *auto != "" {
		if err := coord.NewClient(stateDir).SetAutoSleep(context.Background(), name, *auto == "on"); err != nil {
			fatal(err)
		}
		fmt.Printf("takt: auto-sleep %s for %s\n", *auto, name)
	}
	if *interactive != "" {
		if err := coord.NewClient(stateDir).SetInteractive(context.Background(), name, *interactive == "on"); err != nil {
			fatal(err)
		}
		if *interactive == "on" {
			fmt.Printf("takt: Interactive on for %s: someone is using this machine; Takt keeps 2 cores (1 on 4 or fewer) and 4 GB free and runs jobs at the lowest priority, the running ones too\n", name)
		} else {
			fmt.Printf("takt: Interactive off for %s: jobs there, the running ones too, run at normal priority and may use all of it\n", name)
		}
	}
	for _, c := range caps {
		if c.v == "" {
			continue
		}
		if err := coord.NewClient(stateDir).SetCapability(context.Background(), name, c.key, c.v == "on"); err != nil {
			fatal(err)
		}
		fmt.Printf("takt: %s %s for %s\n", c.label, c.v, name)
		if c.key == "windows_vms" && c.v == "off" {
			fmt.Printf("takt: %s stops any Windows image build or download and deletes its Windows image\n", name)
		}
	}
	if *paused != "" {
		runPause(stateDir, name, *paused == "on")
	}
}

// runPause stops using a machine (on) or uses it again; an empty name is
// this machine.
func runPause(stateDir, name string, on bool) {
	res, err := coord.NewClient(stateDir).SetPaused(context.Background(), name, on)
	if err != nil {
		fatal(err)
	}
	m := res.Machine
	label := displayMachineName(m)
	if !on {
		fmt.Printf("takt: using %s again; it takes jobs\n", label)
		return
	}
	requeued := "nothing was running there"
	if res.Requeued == 1 {
		requeued = "the 1 job running there went back to the queue"
	} else if res.Requeued > 1 {
		requeued = fmt.Sprintf("the %d jobs running there went back to the queue", res.Requeued)
	}
	fmt.Printf("takt: stopped using %s since %s: Takt runs nothing there and doesn't sleep or wake it; %s. takt use-again %s lets it run jobs again\n",
		label, sinceClock(m.PausedSince), requeued, m.Name)
}

// sinceClock writes when something happened for "since ...": the time
// today, and the day as well when it was earlier.
func sinceClock(t time.Time) string {
	t = t.Local()
	now := time.Now()
	y, mo, d := now.Date()
	today := time.Date(y, mo, d, 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return t.Format("15:04")
	case !t.Before(today.AddDate(0, 0, -1)):
		return "yesterday " + t.Format("15:04")
	default:
		return t.Format("2 Jan 15:04")
	}
}

// machineStateLine is a machine's state for takt machines and takt status.
func machineStateLine(m model.Machine) string {
	state := "online"
	if !m.Online {
		if m.Asleep() {
			state = "asleep since " + sinceClock(m.AsleepSince)
		} else if m.WaitingForLogin() {
			state = "waiting for login since " + sinceClock(m.ShutDownAt)
		} else if !m.OfflineSince.IsZero() {
			state = "offline since " + sinceClock(m.OfflineSince)
		} else {
			state = "offline"
		}
		if m.Paused() {
			state += ", stopped"
		}
	} else if m.Paused() {
		state = "stopped since " + sinceClock(m.PausedSince)
	} else if time.Now().Before(m.CooldownUntil) {
		state = "cooldown"
	} else if st := m.MachineState(); st != model.StateReady {
		state = st
	}
	return state
}
