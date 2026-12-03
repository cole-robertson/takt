package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/link"
	mcpserver "takt.now/takt/internal/mcp"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/sched"
	"takt.now/takt/internal/sysinstall"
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
	coord.SaySkew = sayOncePerSession

	switch sub {
	case "worker":
		os.Exit(worker.RunCLI(args))
	case "serve":
		runServe(stateDir, args)
	case "init":
		runProjectInit(args)
	case "setup":
		runMachineSetup(args)
	case "uninstall":
		runUninstall(args)
	case "agents": // hidden: a system install teaches the person's agents as them
		runAgents(args)
	case "system":
		runSystem(args)
	case "install-wizard": // hidden: what the one-line installers run once takt is installed
		runWizard(args)
	case "approve", "deny":
		runApprove(stateDir, sub, args)
	case "config":
		runConfig(args)
	case "machines": // hidden: takt status lists the machines too
		runMachines(stateDir)
	case "capabilities":
		runCapabilities(stateDir, args)
	case "join":
		runJoinHost(stateDir, args)
	case "join-command":
		runJoinCommand(stateDir, args)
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
	case "stop-using", "use-again": // hidden: takt machine set <machine> --jobs off|on's old names
		if len(args) > 1 {
			fatal(fmt.Errorf("usage: takt %s [machine] (no machine: this one, on a joined machine)", sub))
		}
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		runStopUsing(stateDir, name, sub == "stop-using")
	case "machine":
		runMachineSet(stateDir, args)
	case "remove":
		if len(args) != 1 {
			fatal(fmt.Errorf("usage: takt remove <machine>"))
		}
		client := coord.NewClient(stateDir)
		machineOS := ""
		if ms, err := client.Machines(context.Background()); err == nil {
			for _, m := range ms {
				if m.Name == args[0] {
					machineOS = m.OS
				}
			}
		}
		if err := client.RemoveMachine(context.Background(), args[0]); err != nil {
			fatal(err)
		}
		fmt.Println(removedMachineText(args[0], machineOS))
	case "submit": // hidden: takt run --detach's old name, which agents and scripts use
		runSubmit(stateDir, args, false)
	case "run":
		runSubmit(stateDir, args, true)
	case "wait":
		runWait(stateDir, args)
	case "artifacts":
		if len(args) != 1 {
			fatal(fmt.Errorf("usage: takt artifacts <job-id> (writes a finished job's --artifact files into its checkout)"))
		}
		j, err := coord.NewClient(stateDir).Wait(context.Background(), args[0])
		if err != nil {
			fatal(err)
		}
		if n := deliverArtifacts(stateDir, j); n == 0 {
			fmt.Printf("takt: %s has no artifacts waiting (written already, or it made none)\n", j.ID)
		}
	case "logs":
		runLogs(stateDir, args)
	case "cancel":
		runCancel(stateDir, args)
	case "skill":
		runSkill(args)
	case "drain":
		if len(args) == 1 && args[0] == "--cancel" {
			if err := coord.NewClient(stateDir).CancelDrain(context.Background()); err != nil {
				fatal(err)
			}
			fmt.Println("takt: the coordinator starts jobs again")
			return
		}
		if len(args) > 0 {
			fatal(fmt.Errorf("usage: takt drain [--cancel]"))
		}
		if err := coord.NewClient(stateDir).Drain(context.Background()); err != nil {
			fatal(err)
		}
		fmt.Printf("takt: drained: no job runs, and none starts until the coordinator restarts. Without a restart it starts jobs again in %s by itself; takt drain --cancel does it now\n", coord.DrainHold)
	case "status":
		runStatus(stateDir, args)
	case "hook":
		runHook(args)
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
	case "version", "--version":
		fmt.Println(model.BuildVersion)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "takt: unknown command %q\n", sub)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Println(`takt: the job scheduler for your coding agents

Jobs:
  takt run [flags] -- <cmd>    Run a command, stream its log, exit with its code
  takt run [flags] <job>       Run a job from takt.yml
  takt run --detach ...        Queue it and print its id at once
  takt wait <id>               Wait for a job and print how it ended
  takt artifacts <id>          Write a finished job's --artifact files into its checkout
  takt logs <id>               Print a job's log
  takt logs <id> -f            Follow it until the job ends; exit with its code
  takt logs <id> --until <re>  Wait until a log line matches (a ready line)
  takt cancel <id>             Cancel a job
  takt status [--json]         Machines, and running and queued jobs
  takt capabilities [--json]   What jobs can ask for, and where it runs

Machines:
  takt machine set <machine> --jobs on|off
                               Run jobs there, or nothing (they go back to the queue)
  takt machine set <machine> --auto-sleep on|off
                               Sleep it when idle, wake it when work needs it
  takt machine set <machine> --interactive on|off
                               Someone uses it: keep 2 cores and 4 GB free
  takt machine set <machine> --windows|--macos|--linux-vm on|off
                               Run those jobs there in VMs, or not
  takt machine check <machine> Read its power settings again
  takt sleep <machine>         Put a machine to sleep now
  takt wake <machine>          Wake a machine now
  takt approve [code]          Let a machine join (no code: list those asking)
  takt deny <code>             Turn a machine away
  takt remove <machine>        Remove a machine from the fleet

Fleet setup:
  takt setup [--no-agents]     Make this machine the coordinator
  takt join <host> [--name <name>] [--not-used] [--host <address>] [--tunnel] [--no-agents]
                               Join another machine over SSH, in one step
  takt join-command [--windows] [--not-used] [--host <address>]
                               Print the line that joins another machine
  takt init                    Say how Takt runs this repo; write takt.yml
  takt config migrate          Write takt.yml from this project's takt.toml
  takt machine setup-interactive
                               Once, as root on Linux: containers yield too
  takt drain [--cancel]        Hold new jobs and wait for running ones, for a restart
  takt serve                   Run the coordinator in the foreground
  takt uninstall               Remove Takt from this machine
  takt version                 Print Takt's version

Agents:
  takt protect --self          Shield the calling agent session from jobs
  takt agent [flags] -- <cmd>  Start an agent session in a protected scope
  takt skill install|print     Install or print the agent skill (and the agents' hook)
  takt hook pre-tool           The agents' hook: send heavy shell commands to Takt
  takt hook check              Say whether the agents here run that hook (Codex: once trusted)
  takt mcp                     Run the MCP server on stdio

Run takt <command> -h for its flags.`)
}

// secondCoordinator says why a coordinator must not start here: this
// machine's worker belongs to another machine's fleet, and a coordinator
// here would advertise itself as a fleet and run a reaper. A coordinator
// with a state directory of its own (TAKT_STATE_DIR: a test, a staged one)
// may.
func secondCoordinator(stateDir string) string {
	if stateDir != "" {
		return ""
	}
	cfg, ok, _ := worker.JoinedConfig()
	if !ok || link.IsLocalURL(cfg.URL) {
		return ""
	}
	if pin, ok := link.OwnPin(coord.DefaultStateDir()); ok && pin == cfg.Pin {
		return "" // its worker pinned this very coordinator's key: it is this machine's
	}
	return fmt.Sprintf("this machine's worker belongs to the fleet of %s, so it runs no coordinator of its own (it would advertise itself as a fleet and reap jobs). Run takt serve on that machine; to make this one a coordinator, leave that fleet first (takt remove %s there).", cfg.URL, cfg.Name)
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

	if why := secondCoordinator(stateDir); why != "" {
		fmt.Fprintln(os.Stderr, "takt serve: "+why)
		os.Exit(sysinstall.ExitRemoved) // the service manager doesn't start it again
	}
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
		// The installer's wizard finds this coordinator on the local network.
		go c.AdvertiseOnLAN(ctx)
		c.StartTunnels(ctx) // reverse SSH tunnels to machines that can't reach this one
		if home, err := os.UserHomeDir(); err == nil {
			install.RefreshSkills(home) // an update brings its own skill
		}
	}
	go c.CollectRegistryGarbage(ctx)
	fmt.Printf("takt coordinator listening on %s\n", coord.SocketPath(stateDir))
	if err := c.ServeUnix(ctx); err != nil {
		fatal(err)
	}
}

func runProjectInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt init")
		fmt.Fprintln(os.Stderr, "Say how Takt runs this repository (its devcontainer or Dockerfile), and write a commented takt.yml if there is none.")
	}
	_ = fs.Parse(args)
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
}

func runMachineSetup(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	perUser := fs.Bool("user", false, "Set Takt up for you alone (no administrator; it runs while you are logged in, or lingering)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: takt setup [--user] [--no-agents]")
		fmt.Fprintln(os.Stderr, "Set up this machine as the coordinator: the coordinator service and this machine's worker, the takt protect slices (Linux), and Takt's skill and MCP server for your coding agents.")
		fmt.Fprintln(os.Stderr, "By default Takt runs for the whole machine, from boot, as an account of its own (sudo once); --user sets it up for you alone.")
		fmt.Fprintln(os.Stderr, "On a Mac it sets Takt up for you (per user) by default, as macOS VMs run only from a login; --whole-machine runs it from boot instead, for Linux container jobs only. sudo takt setup --user moves a Mac set up for the whole machine back to you, keeping its worker, settings and caches.")
		if w := sysinstall.WorkerOf(os.Getenv("USER")); w != "" {
			fmt.Fprintf(os.Stderr, "This machine is a worker of %s: takt setup moves its worker to the system install and runs no coordinator here (--coordinator would).\n", w)
		}
		fmt.Fprintln(os.Stderr, "Other machines join with takt join <host>, or by running the installer there.")
		fs.PrintDefaults()
	}
	noAgents := fs.Bool("no-agents", false, "Don't install Takt's skill and MCP server for this machine's coding agents")
	cache := fs.String("cache", "", "For the whole machine: keep Takt's cache (images, build caches, VM images) in this folder, on a disk of your choice")
	move := addMoveFlags(fs)
	asCoordinator := fs.Bool("coordinator", false, "Run a coordinator here even though this machine's worker belongs to another machine's fleet (a joined machine otherwise stays a worker)")
	whole := fs.Bool("whole-machine", false, "On a Mac: set Takt up for the whole machine, from boot, for Linux container jobs only (a Mac is set up per user by default: macOS VMs run only from a login)")
	_ = fs.Parse(args)
	_, systemInstalled := paths.SystemInstall()
	if *perUser && systemInstalled && runtime.GOOS == "darwin" {
		moveToUser(*noAgents, args) // back from the system install, keeping the worker
		return
	}
	if !*perUser && sysinstall.Supported() == nil && (runtime.GOOS != "darwin" || *whole || systemInstalled) {
		systemSetup(*noAgents, *asCoordinator, *cache, move, args)
		return
	}
	if runtime.GOOS == "darwin" && !*perUser {
		fmt.Println("takt: setting Takt up for you on this Mac (per user), so macOS VMs run from your login; takt setup --whole-machine runs it from boot instead, for Linux container jobs only")
	}
	exe, _ := os.Executable()
	if _, err := install.InitWith(exe, !*noAgents); err != nil {
		fatal(err)
	}
	if runtime.GOOS == "windows" {
		if *perUser {
			setupWindows(filepath.Dir(exe))
		} else {
			setupWindowsSystem(exe)
		}
		return
	}
	if !worker.HasServiceManager() && !coordinatorRuns(coord.DefaultStateDir()) {
		fmt.Println("\nThis machine has no systemd user manager (a container, say), so nothing starts the coordinator: run takt serve, keep it running, then run takt setup again.")
		return
	}
	if err := joinOwnWorker(coord.DefaultStateDir()); err != nil {
		fmt.Fprintf(os.Stderr, "takt: this machine's worker didn't join: %v (run takt setup again once the coordinator is up)\n", err)
	} else if hint := worker.ContainersSetupHint(); hint != "" {
		fmt.Println(hint)
	}
}

// setupWindows says how to start Takt's services on Windows, where takt.exe
// registers no Scheduled Task itself (install/windows.go): first the
// coordinator's, then, once it runs, this machine's worker's.
func setupWindows(dir string) {
	stateDir := coord.DefaultStateDir()
	if !coordinatorRuns(stateDir) {
		fmt.Printf("\nStart the coordinator at each logon: in PowerShell (not as administrator), run\n\n  %s\n\nthen run takt setup again, and this machine runs jobs too.\n", install.WindowsCoordinatorTask(dir))
		return
	}
	if err := joinOwnWorker(stateDir); err != nil {
		fmt.Fprintf(os.Stderr, "takt: this machine's worker didn't join: %v\n", err)
		return
	}
	fmt.Println("\nWhat this machine's jobs and VMs need:")
	worker.PrepareWindows(os.Stdout)
	fmt.Printf("\nRun this machine's worker at each logon: in PowerShell (not as administrator), run\n\n  %s\n", install.WindowsWorkerTask(dir))
}

// deprecatedSubmitArgs turns --kind, --name's old spelling, into --name,
// with a note, in the flags before the command.
func deprecatedSubmitArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		switch {
		case a == "--fail-fast" || a == "-fail-fast" || a == "--fail-fast=true" || a == "--exclusive" || a == "-exclusive":
			// Gone flags scripts still pass: a --group now fails fast by
			// itself, and --exclusive did nothing for a while. Dropped
			// quietly so the scripts keep working.
			continue
		case a == "--kind" || a == "-kind":
			a = "--name"
		case strings.HasPrefix(a, "--kind=") || strings.HasPrefix(a, "-kind="):
			a = "--name=" + a[strings.Index(a, "=")+1:]
		default:
			out = append(out, a)
			continue
		}
		fmt.Fprintln(os.Stderr, "takt: --kind is now --name; it still works for now")
		out = append(out, a)
	}
	return out
}

// runConfig is `takt config migrate`: it writes the project's takt.yml from
// its takt.toml, and leaves takt.toml for the person to delete.
func runConfig(args []string) {
	if len(args) != 1 || args[0] != "migrate" {
		fatal(fmt.Errorf("usage: takt config migrate (writes takt.yml from this project's takt.toml)"))
	}
	wd, _ := os.Getwd()
	_, dir, err := config.FindAndLoad(wd)
	if err != nil {
		fatal(err)
	}
	if dir == "" {
		dir = wd
	}
	if _, err := os.Stat(filepath.Join(dir, "takt.toml")); err != nil {
		fatal(fmt.Errorf("no takt.toml in %s: nothing to migrate", dir))
	}
	path, err := config.MigrateTOML(dir)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("takt: wrote %s from takt.toml; check it, then delete takt.toml\n", path)
}

// runUninstall removes Takt from this machine; on Windows it prints the
// PowerShell line that does, as takt setup prints the ones that set it up.
func runUninstall(args []string) {
	if _, ok := paths.SystemInstall(); ok && runtime.GOOS != "windows" {
		systemUninstall(args)
		return
	}
	if len(args) > 0 {
		fatal(fmt.Errorf("usage: takt uninstall (removes Takt's services, files and program from this machine)"))
	}
	exe, _ := os.Executable()
	if _, ok := paths.SystemInstall(); ok && runtime.GOOS == "windows" {
		uninstallWindowsSystem(exe)
		return
	}
	if runtime.GOOS == "windows" {
		home, _ := os.UserHomeDir()
		gone, agentNotes := install.RemoveAgents(home) // the agents' MCP servers: takt.exe can take those back itself
		for _, g := range gone {
			fmt.Println("takt: removed " + g)
		}
		for _, n := range agentNotes {
			fmt.Println("takt: " + n)
		}
		fmt.Printf("In PowerShell (not as administrator), run this to remove Takt from this machine:\n\n  %s\n\n", install.WindowsUninstallLine(os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA"), home))
		fmt.Println("It removes Takt's Scheduled Tasks, files and Linux VM (its WSL distro). Windows features Takt's setup turned on (the Hypervisor Platform, the Virtual Machine Platform, WSL), Git for Windows and QEMU stay, as other programs may use them; turn them off in Windows Features, or uninstall them in Settings, if nothing else needs them.")
		fmt.Println("A coordinator forgets a machine with takt remove <machine>; this one goes offline until then.")
		return
	}
	stateDir := coord.DefaultStateDir()
	removed, notes, err := install.Uninstall(exe, func() bool { return coordinatorRuns(stateDir) })
	if err != nil {
		fatal(err)
	}
	for _, p := range removed {
		fmt.Println("takt: removed " + p)
	}
	for _, n := range notes {
		fmt.Println("takt: " + n)
	}
	fmt.Println("takt: Takt is gone from this machine. If it was a worker of another machine's coordinator, takt remove <machine> there forgets it.")
}

// removedMachineText says what takt remove did, and what the machine's
// worker removes and keeps when it next connects.
func removedMachineText(name, machineOS string) string {
	head := fmt.Sprintf("takt: removed %s. Its worker uninstalls itself when it next connects", name)
	switch machineOS {
	case "windows":
		return head + ": its Scheduled Task, files, programs and Linux VM (its WSL distro). The Windows features, Git and QEMU stay, as other programs may use them."
	case "darwin":
		return head + ": its service, Takt's files and caches. Tart and its VM images in ~/.tart stay, the Linux VM with the images Takt built in it among them: rm -rf ~/.tart on " + name + " removes them."
	}
	return head + ": its service, Takt's slices, files and caches, and the containers, images and volumes Takt made in Docker. The base images Takt's builds pulled and Docker's build cache stay, as other projects may use them: docker image prune -a and docker builder prune on " + name + " remove what nothing uses."
}

// runJoinCommand prints the lines that join a machine.
func runJoinCommand(stateDir string, args []string) {
	const joinUsage = "usage: takt join-command [--windows] [--not-used] [--host <address>]"
	fs := flag.NewFlagSet("join-command", flag.ExitOnError)
	windowsOnly := fs.Bool("windows", false, "Print only the Windows (PowerShell) line, on stdout")
	notUsed := fs.Bool("not-used", false, "Join the machine with Run jobs here off: Takt sends it no fleet job until you turn it on (takt machine set <name> --jobs on); takt run --machine <name> from the coordinator's machine tests it meanwhile")
	host := fs.String("host", "", "Fetch the installer from this coordinator address, and have the worker try it first (a tunnel's or a tailnet's), with or without a port")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, joinUsage)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fatal(errors.New(joinUsage))
	}
	lines, hosts, err := coord.NewClient(stateDir).JoinCommand(context.Background(), coord.JoinOptions{NotUsed: *notUsed, Host: *host})
	if err != nil {
		fatal(err)
	}
	notUsedNote := "It joins with Run jobs here off: Takt sends it no fleet job until you turn that on (takt machine set <name> --jobs on, or Run jobs here in its ⋯ menu). Meanwhile takt run --machine <name> from the coordinator's machine runs a test job there."
	if *windowsOnly {
		// Only the line on stdout, so it can be passed on as it is.
		if lines.PowerShell == "" {
			fatal(fmt.Errorf("this coordinator has no Windows join line yet (update it)"))
		}
		fmt.Fprintln(os.Stderr, "Run this in PowerShell on the Windows machine (from cmd or over SSH: powershell -NoProfile -Command \"<line>\"); add -Name <name> at its end to choose its name. The token works once.")
		if *notUsed {
			fmt.Fprintln(os.Stderr, notUsedNote)
		}
		fmt.Println(lines.PowerShell)
		return
	}
	fmt.Println("Run this on a Linux or macOS machine to join it (or: ssh <host> '<line>'); add --name <name> at its end to choose the machine's name. The token works once.")
	fmt.Println()
	fmt.Println(lines.Sh)
	if lines.PowerShell != "" {
		fmt.Println()
		fmt.Println("Or on a Windows machine, in PowerShell (from cmd or over SSH: powershell -NoProfile -Command \"<line>\"), with the same token. Add -Name <name> at its end to choose the machine's name:")
		fmt.Println()
		fmt.Println(lines.PowerShell)
	}
	if code, err := coord.NewClient(stateDir).JoinCode(context.Background(), coord.JoinOptions{NotUsed: *notUsed, Host: *host}); err == nil && code != "" {
		fmt.Println()
		fmt.Println("Or install with the one-line installer there and paste this join code when it asks (it works once):")
		fmt.Println()
		fmt.Println(code)
	}
	if *notUsed {
		fmt.Println()
		fmt.Println(notUsedNote)
	}
	if len(hosts) > 1 {
		fmt.Println()
		fmt.Printf("If %s doesn't reach this machine from there, replace it with %s, or print the line again with --host <address>. The worker tries every address.\n", hosts[0], strings.Join(hosts[1:], " or "))
	}
}

// runApprove lets the machine asking to join with code in (takt approve),
// or turns it away (takt deny); with no code it lists those asking.
func runApprove(stateDir, sub string, args []string) {
	client := coord.NewClient(stateDir)
	if len(args) == 0 && sub == "approve" {
		ps, err := client.PendingPairs(context.Background())
		if err != nil {
			fatal(err)
		}
		if len(ps) == 0 {
			fmt.Println("takt: no machine is asking to join")
			return
		}
		for _, p := range ps {
			fmt.Printf("  %s  %s (%s/%s, from %s), asked %s ago\n", p.Code, p.Machine, p.OS, p.Arch, p.From, time.Since(p.At).Round(time.Second))
		}
		fmt.Println("Approve one only if that machine shows the same code: takt approve <code>")
		return
	}
	if len(args) != 1 {
		fatal(fmt.Errorf("usage: takt %s <code>", sub))
	}
	p, err := client.DecidePair(context.Background(), args[0], sub == "approve")
	if err != nil {
		fatal(err)
	}
	if sub == "approve" {
		fmt.Printf("takt: %s may join; its installer finishes by itself\n", p.Machine)
	} else {
		fmt.Printf("takt: %s may not join\n", p.Machine)
	}
}

// runHereWithoutCoordinator says whether takt run may run a job in place
// after its submit failed with err: only when no coordinator answered at
// all, never when one refused it (its reason is the answer), and never
// when the job names another machine with --machine.
func runHereWithoutCoordinator(err error, pin string, here []string) bool {
	if !coord.Unreachable(err) || errors.Is(err, coord.ErrNotJoined) {
		return false
	}
	if pin == "" {
		return true
	}
	for _, n := range here {
		if n != "" && n == pin {
			return true
		}
	}
	return false
}

// thisMachineNames are the names this machine may go by in its fleet.
func thisMachineNames() []string {
	names := []string{worker.DefaultMachineName()}
	if cfg, ok, _ := worker.JoinedConfig(); ok {
		names = append(names, cfg.Name)
	}
	return names
}

// coordinatorRuns says whether a coordinator answers on this machine.
func coordinatorRuns(stateDir string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := coord.NewClient(stateDir).Status(ctx)
	return err == nil
}

// joinOwnWorker joins this machine's worker to the coordinator just set up,
// over loopback, so this machine runs jobs like every other.
func joinOwnWorker(stateDir string) error {
	return joinOwnWorkerAs(stateDir, worker.DefaultMachineName())
}

// joinOwnWorkerAs is joinOwnWorker under name.
func joinOwnWorkerAs(stateDir, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := coord.NewClient(stateDir)
	for {
		cfg, err := client.JoinSelf(ctx, name)
		if err == nil {
			cfg.VMsByDefault = runtime.GOOS == "windows" // its setup installs what its VMs need (setupWindows)
			return worker.Join(cfg)
		}
		select {
		case <-ctx.Done():
			return err // the service is still starting, or isn't running
		case <-time.After(time.Second):
		}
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
			label, state, m.OS, m.Arch, m.Cores, m.MemAvailMB, m.MemTotalMB, desk, strings.Join(m.Features, ","))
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
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	prioStr := fs.String("priority", "P1", "Priority class: P0 (urgent/ship), P1 (check, default), P2 (explore), P3 (idle)")
	cores := fs.Int("cores", 0, "CPU cores needed; omit to auto-size from history, 1 for a new name")
	mem := fs.String("mem", "", "RAM needed (e.g. 512M, 4G); omit to auto-size from history, 2G for a new name")
	gpuMem := fs.Int("gpu-mem", 0, "GPU VRAM needed in MB")
	features := fs.String("feature", "", "What the job needs, comma-separated, never a machine: darwin (macOS VM), windows (a Windows machine or VM), xcode, ios-simulator, arm64, amd64, or a GPU capability: cuda, nvenc, vaapi, vulkan, opengl, rocm, metal. Leave it out by default")
	here := fs.Bool("here", false, "Run on this machine, in the working directory as it is: only for this machine's running services (a dev server you look at, the local database, a browser against the local app) or attached devices")
	jobName := fs.String("name", "", "Job name, for history, sizing and the dashboard")
	cwd := fs.String("cwd", "", "Working directory (defaults to current dir)")
	groupID := fs.String("group", "", "Group id shared by related jobs: when one fails, the others are cancelled")
	supersede := fs.String("supersede", "", "Cancel older queued or running jobs with this key")
	noCache := fs.Bool("no-cache", false, "Run afresh: attach to no identical job already running, and run a project's Windows setup again even if it failed before")
	canary := fs.String("canary", "", "Run with this staged takt build (deploy canary; never attaches to an identical job)")
	timeoutSec := fs.Int("timeout", 3600, "Timeout in seconds")
	detach := fs.Bool("detach", false, "Queue it and print its id at once; takt wait <id> waits for it")
	fromHook := fs.String("from-hook", "", "Set by Takt's agent hook when it moved the command into this job (command, or a git hook and verb such as pre-commit/commit): the job's first line says so")
	// Testing one machine (a new one, before it takes fleet jobs; Takt's
	// own canary) needs a job sent there by name. Everything else asks for
	// what it needs, so the whole fleet shares the work.
	pinMachine := fs.String("machine", "", "Run on this machine only, to test it (a machine that is not used takes it only from the coordinator's machine). Jobs otherwise say what they need, never a machine")
	var artifacts, envSpecs, withDirs stringListFlag
	fs.Var(&envSpecs, "env", "Pass NAME or NAME=VALUE to the job (repeatable; secrets go in takt.yml)")
	fs.Var(&artifacts, "artifact", "A path or glob to copy back after the job (repeatable)")
	fs.Var(&withDirs, "with", "Another local git repository the job builds against, uncommitted changes included, checked out beside the job's own where it sits relative to it here (repeatable; e.g. --with ../lib)")
	args = deprecatedSubmitArgs(args)
	_ = fs.Parse(args)
	if *detach {
		block = false
	}
	memMB := 0
	if *mem != "" {
		var ok bool
		if memMB, ok = config.ParseMemMB(*mem); !ok {
			fatal(fmt.Errorf("--mem %q: give a size like 512M or 4G", *mem))
		}
	}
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
	if *features != "" {
		for _, f := range strings.Split(*features, ",") {
			f = strings.TrimSpace(f)
			switch {
			case f == "":
			case strings.HasPrefix(f, "on:"):
				fatal(coord.ErrPinnedToMachine)
			case f == "local":
				fmt.Fprintln(os.Stderr, "takt: --feature local is now --here; it still works for now")
				*here = true
			default:
				featList = append(featList, f)
			}
		}
	}

	commandStr := joinCommandArgs(cmdParts)
	resolvedEnv := resolveEnvFlags(envSpecs)
	project := gitship.ProjectName(*cwd)
	jobReq := model.Job{
		Command:      commandStr,
		WorkDir:      *cwd,
		Env:          resolvedEnv,
		Kind:         *jobName,
		Here:         *here,
		PinMachine:   *pinMachine,
		Project:      project,
		RequestedBy:  requester(),
		Priority:     prio,
		GroupID:      *groupID,
		SupersedeKey: *supersede,
		Canary:       *canary,
		NoCache:      *noCache,
		TimeoutSec:   *timeoutSec,
		Artifacts:    artifacts,
		WithDirs:     withDirs, // relative ones are from WorkDir
		Detached:     !block,
		SubmitterPID: os.Getpid(),
		Needs: model.Needs{
			Cores:    *cores,
			MemMB:    memMB,
			GPUMemMB: *gpuMem,
			Features: featList,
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

	// Inside a Takt job already (a script that sends its steps to Takt,
	// run as a job itself): run it in that job, when it asks for nothing
	// that job may lack (runsInOuterJob); else it is a job of its own.
	if id := insideJob(); id != "" && runsInOuterJob(jobReq, block) {
		if code := runInJob(id, jobReq.Command, *cwd, jobReq.Env, jobReq.TimeoutSec, os.Stdout, os.Stderr); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Ship the git repo to any eligible worker, to run in the project's own
	// container (its Dockerfile, devcontainer or takt.yml image) or a macOS VM.
	client := coord.NewClient(stateDir)
	if hint := coord.HereHint(jobReq); hint != "" && *fromHook == "" {
		fmt.Fprintln(os.Stderr, "takt: "+hint)
	}
	if !jobReq.Here {
		machines, _ := client.Machines(context.Background())
		sealed, shipErr := coord.ShipProject(context.Background(), client, machines, &jobReq)
		if shipErr != nil && !(block && coord.Unreachable(shipErr)) {
			fatal(shipErr) // an unreachable coordinator falls back below
		}
		jobReq.SealedSecrets = sealed
	}
	// A --here job runs on this machine as this person: it gets this
	// session's display, bus and compositor, so a job that needs them finds them.
	jobReq.TakeHereSession(os.LookupEnv)

	j, err := client.Submit(context.Background(), jobReq)
	if err != nil {
		if block && runHereWithoutCoordinator(err, *pinMachine, thisMachineNames()) {
			// With no coordinator, run it here under a scope with the same
			// memory cap, and say so: the work still gets done.
			fmt.Fprintf(os.Stderr, "takt: coordinator unreachable (%v); running here under the same limits (mem=%dMB)\n", err, jobReq.Needs.MemMB)
			res := worker.Exec(context.Background(), worker.ExecRequest{
				JobID:      fmt.Sprintf("local-%d", time.Now().Unix()),
				Command:    jobReq.Command,
				WorkDir:    *cwd,
				Env:        jobReq.Env,
				Cores:      jobReq.Needs.Cores,
				MemMB:      jobReq.Needs.MemMB,
				Priority:   prio,
				TimeoutSec: jobReq.TimeoutSec,
			}, os.Stdout)
			if res.FailReason != "" {
				fmt.Fprintln(os.Stderr, "takt: "+worker.CapStopped(res.FailReason))
			}
			if res.ExitCode != 0 {
				os.Exit(res.ExitCode)
			}
			return
		}
		fatal(err)
	}
	// The job's id before anything else: an agent that ran this in the
	// background reads it from its output, and waits with it. A command
	// the hook moved here says so, with the id, instead.
	if *fromHook != "" {
		fmt.Fprintln(os.Stderr, fromHookLine(*fromHook, j.ID))
	} else {
		fmt.Fprintln(os.Stderr, submittedLine(j, block))
	}
	if j.AttachedTo != "" {
		// It runs nothing of its own: say whose run it shares, so its
		// submitter knows where its result and artifacts come from.
		fmt.Fprintf(os.Stderr, "takt: %s (--no-cache runs it afresh)\n", j.Reason)
	}
	if !block {
		fmt.Printf("%s %s\n", j.ID, j.State)
		return
	}
	stopSaying := sayWhyItWaits(stateDir, j.ID)
	done, err := coord.NewClient(stateDir).Wait(context.Background(), j.ID)
	stopSaying()
	if err != nil {
		fatal(err)
	}
	if logs, err := coord.NewClient(stateDir).Logs(context.Background(), done.ID); err == nil && logs != "" {
		fmt.Print(logs)
	}
	deliverArtifacts(stateDir, done)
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
	for _, h := range done.FailHints {
		fmt.Fprintf(os.Stderr, "takt: hint: %s\n", h)
	}
	if done.State != model.StateDone {
		if done.ExitCode != 0 {
			os.Exit(done.ExitCode)
		}
		os.Exit(1)
	}
}

// submittedLine is what takt run says first, on stderr, once its job is
// in: its id and how to wait for it from elsewhere. A detached submit's
// stdout stays "<id> <state>" for scripts.
func submittedLine(j model.Job, block bool) string {
	line := fmt.Sprintf("takt: job %s %s", j.ID, j.State)
	if j.Kind != "" {
		line += fmt.Sprintf(" (%s)", j.Kind)
	}
	if block {
		return line + fmt.Sprintf("; waiting here. Elsewhere: takt wait %s, or takt logs %s --until <regex>", j.ID, j.ID)
	}
	return line + fmt.Sprintf("; takt wait %s for its result, or takt logs %s --until <regex>", j.ID, j.ID)
}

// deliverArtifacts writes the artifacts the coordinator kept for j into
// its checkout, as the person running this (a system install's service
// never writes into a home), and says what it wrote; it returns how many.
func deliverArtifacts(stateDir string, j model.Job) int {
	written, err := coord.NewClient(stateDir).DeliverArtifacts(context.Background(), j)
	if err != nil {
		fmt.Fprintf(os.Stderr, "takt: warning collecting artifacts: %v\n", err)
	}
	if len(written) > 0 {
		fmt.Fprintf(os.Stderr, "takt: collected %d artifact(s): %s\n", len(written), strings.Join(written, ", "))
	}
	return len(written)
}

// sayWhyItWaits tells, on stderr, why job id still waits in the queue after
// a few seconds, and again whenever that changes, until stop is called: a
// takt run that waits says so rather than going quiet.
func sayWhyItWaits(stateDir, id string) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		said := ""
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			st, err := coord.NewClient(stateDir).Status(ctx)
			if err != nil {
				continue
			}
			for _, q := range st.Queued {
				if q.ID == id && q.WaitReason != "" && q.WaitReason != said && ctx.Err() == nil {
					said = q.WaitReason
					fmt.Fprintf(os.Stderr, "takt: %s waits: %s\n", id, said)
				}
			}
		}
	}()
	return cancel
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
	deliverArtifacts(stateDir, j)
	if usage := j.UsageSummary(); usage != "" {
		fmt.Printf("%s %s exit=%d (%s) %s\n", j.ID, j.State, j.ExitCode, usage, j.Reason)
	} else {
		fmt.Printf("%s %s on %s exit=%d duration=%.1fs peak_mem=%dMB %s\n",
			j.ID, j.State, j.Where(), j.ExitCode, ranSeconds(j), j.PeakMemMB, j.Reason)
	}
	if j.SizingHint != "" {
		fmt.Printf("takt: hint: %s\n", j.SizingHint)
	}
	for _, h := range j.FailHints {
		fmt.Printf("takt: hint: %s\n", h)
	}
	if j.State != model.StateDone {
		if j.ExitCode != 0 {
			os.Exit(j.ExitCode)
		}
		os.Exit(1)
	}
}

const logsUsage = "usage: takt logs <job-id> [--follow | -f] [--until <regex>]"

// logsArgs is what takt logs was asked: the job, whether to follow its
// log, and the line to wait for.
type logsArgs struct {
	id     string
	follow bool
	until  string
}

func parseLogsArgs(args []string) (logsArgs, error) {
	var a logsArgs
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-f" || arg == "--follow" || arg == "-follow":
			a.follow = true
		case arg == "--until" || arg == "-until":
			if i+1 >= len(args) {
				return a, errors.New("--until needs a regular expression\n" + logsUsage)
			}
			i++
			a.until = args[i]
		case strings.HasPrefix(arg, "--until="):
			a.until = strings.TrimPrefix(arg, "--until=")
		case strings.HasPrefix(arg, "-"):
			return a, fmt.Errorf("unknown flag %s\n%s", arg, logsUsage)
		case a.id == "":
			a.id = arg
		default:
			return a, errors.New(logsUsage)
		}
	}
	if a.id == "" {
		return a, errors.New(logsUsage)
	}
	return a, nil
}

func runLogs(stateDir string, args []string) {
	a, err := parseLogsArgs(args)
	if err != nil {
		fatal(err)
	}
	client := coord.NewClient(stateDir)
	ctx := context.Background()
	switch {
	case a.until != "":
		re, err := regexp.Compile(a.until)
		if err != nil {
			fatal(fmt.Errorf("--until %q isn't a regular expression: %v", a.until, err))
		}
		var w io.Writer // only the matching line, unless following
		if a.follow {
			w = os.Stdout
		}
		res, err := client.LogsUntil(ctx, a.id, re, w)
		if err != nil {
			fatal(err)
		}
		if res.Matched {
			if !a.follow {
				fmt.Println(res.Line)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "takt: %s ended before a line matched %q: %s\n", a.id, a.until, endedLine(ctx, client, a.id))
		if !a.follow {
			if logs, err := client.Logs(ctx, a.id); err == nil && logs != "" {
				fmt.Fprintf(os.Stderr, "takt: the end of its log:\n%s\n", tailOf(logs, 20))
			}
		}
		os.Exit(1)
	case a.follow:
		state, err := client.FollowLogs(ctx, a.id, os.Stdout)
		if err != nil {
			fatal(err)
		}
		if state.Terminal() {
			return // it was over already: its log is all there is
		}
		j, err := client.Wait(ctx, a.id)
		if err != nil {
			fatal(err)
		}
		if j.State != model.StateDone {
			fmt.Fprintf(os.Stderr, "takt: %s %s\n", j.ID, jobEnd(j))
			if j.ExitCode != 0 {
				os.Exit(j.ExitCode)
			}
			os.Exit(1)
		}
	default:
		logs, err := client.Logs(ctx, a.id)
		if err != nil {
			fatal(err)
		}
		fmt.Print(logs)
	}
}

// endedLine says how job id ended, for a wait for a log line it ended
// before.
func endedLine(ctx context.Context, client *coord.Client, id string) string {
	j, err := client.Wait(ctx, id)
	if err != nil {
		return "it is over"
	}
	return jobEnd(j)
}

// jobEnd is a job's end state in a few words: "failed (exit 2)".
func jobEnd(j model.Job) string {
	detail := fmt.Sprintf("exit %d", j.ExitCode)
	if j.State != model.StateDone && j.Reason != "" && j.Reason != detail {
		detail = j.Reason
	}
	return fmt.Sprintf("%s (%s)", j.State, detail)
}

// tailOf is the last n lines of s.
func tailOf(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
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

	client := coord.NewClient(stateDir)
	st, err := client.Status(context.Background())
	if err != nil {
		fatal(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
		return
	}
	fmt.Printf("Coordinator: %s  Client: %s\n", st.CoordinatorVersion, model.BuildVersion)
	if st.CoordinatorVersion != "" && st.CoordinatorVersion != model.BuildVersion {
		restart := "systemctl --user restart takt.service"
		if _, ok := paths.SystemInstall(); ok {
			restart = "systemctl restart takt.service"
		}
		coord.SayVersionOnce(fmt.Sprintf("takt: the coordinator runs %s, this is %s; restart it with takt drain && %s", st.CoordinatorVersion, model.BuildVersion, restart))
	}
	cwd, _ := os.Getwd()
	writeStatus(os.Stdout, st, client.Caller(cwd), time.Now())
}

// statusOwnEnded is how many of the caller's ended jobs takt status lists.
const statusOwnEnded = 5

// writeStatus is takt status after its version line: the caller's own
// jobs first (running, queued, and the last that ended), then the
// machines, then everyone else's jobs by name and project, never their
// command lines.
func writeStatus(w io.Writer, st model.StatusSummary, caller model.Caller, now time.Time) {
	mine := caller.Mine(st)
	if len(mine) == 0 {
		fmt.Fprintf(w, "Your jobs (from %s): none running, queued or recent\n", caller.Dir)
	} else {
		fmt.Fprintf(w, "Your jobs (from %s), newest first; takt wait <id> waits for one:\n", caller.Dir)
		ended := 0
		for _, j := range mine {
			if j.State.Terminal() {
				if ended == statusOwnEnded {
					break
				}
				ended++
			}
			fmt.Fprintf(w, "  %s\n", model.JobLine(j, true, now))
		}
	}
	fmt.Fprintf(w, "\nMachines (%d):\n", len(st.Machines))
	for _, m := range st.Machines {
		label := displayMachineName(m.Machine)
		state := machineStateLine(m.Machine)
		fmt.Fprintf(w, "  %-18s %-20s %s/%-5s cores=%d/%d  mem_res=%dMB  mem_avail=%dMB  running=%d\n",
			label, state, m.OS, m.Arch, m.ReservedCores, m.Cores, m.ReservedMemMB, m.MemAvailMB, m.RunningJobs)
		for _, r := range m.Readiness {
			line := "      · " + r.What + ": " + r.Detail
			if r.Fix != "" {
				line += " (fix: " + r.Fix + ")"
			}
			fmt.Fprintln(w, line)
		}
	}
	fmt.Fprintf(w, "\nRunning (%d), Queued (%d), Dedupe hits (24h): %d\n",
		len(st.Running), len(st.Queued), st.DedupeHits)
	for _, q := range st.Queued {
		if caller.Owns(q) {
			continue
		}
		reason := q.WaitReason
		if reason == "" {
			reason = "waiting"
		}
		size := "auto-sized"
		if q.Needs.Cores > 0 || q.Needs.MemMB > 0 {
			size = fmt.Sprintf("%dc/%dMB", q.Needs.Cores, q.Needs.MemMB)
		}
		fmt.Fprintf(w, "  queued %-24s %-16s %-12s %s  (%s)\n", q.ID, q.Kind, q.Project, size, reason)
	}
	var here []model.Job
	for _, r := range st.Running {
		if r.Here && !caller.Owns(r) {
			here = append(here, r)
		}
	}
	if len(here) > 0 {
		fmt.Fprintf(w, "Here (%d): run on this machine in their checkout, never moved\n", len(here))
		for _, h := range here {
			fmt.Fprintf(w, "  here   %-24s %-16s %s\n", h.ID, h.Kind, h.Project)
		}
	}
	fmt.Fprintf(w, "Submit-to-result (24h): median %.1fs, p90 %.1fs\n", st.MedianSubmitSec, st.P90SubmitSec)
	if len(st.WasteHours) > 0 {
		fmt.Fprintf(w, "Wasted machine-hours (24h):")
		for k, v := range st.WasteHours {
			fmt.Fprintf(w, " %s=%.2fh", k, v)
		}
		fmt.Fprintln(w)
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
		// command called test.
		return nil, err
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

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "takt: %v\n", err)
	os.Exit(1)
}

// displayMachineName names a machine, marking the coordinator's own.
func displayMachineName(m model.Machine) string {
	if m.Coordinator {
		return m.Name + " (coordinator)"
	}
	return m.Name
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
		fatal(fmt.Errorf("usage: takt skill <install [--agents claude,codex,cursor,antigravity,all] [--no-hook]|print>"))
	}
	switch args[0] {
	case "print":
		fmt.Print(install.EmbeddedSkillMarkdown)
	case "install":
		fs := flag.NewFlagSet("skill install", flag.ExitOnError)
		agents := fs.String("agents", "all", "Comma-separated agents: claude, codex, cursor, antigravity, agents, or all")
		noHook := fs.Bool("no-hook", false, "Don't add the hook that sends heavy shell commands to Takt (Claude Code, Codex)")
		_ = fs.Parse(args[1:])
		written, err := install.InstallSkill("", []string{*agents})
		if err != nil {
			fatal(err)
		}
		for _, p := range written {
			fmt.Printf("Installed Takt skill: %s\n", p)
		}
		if *noHook {
			return
		}
		home, err := os.UserHomeDir()
		if err != nil {
			fatal(err)
		}
		hooks, notes := install.InstallHooks(home, worker.AgentProgram(), install.ChosenAgents([]string{*agents}))
		for _, p := range hooks {
			fmt.Printf("Installed Takt hook: %s\n", p)
		}
		for _, n := range notes {
			fmt.Println("takt: " + n)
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
	if len(args) >= 1 && args[0] == "setup-interactive" {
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
	const setUsage = "usage: takt machine set <machine> --auto-sleep on|off | --interactive on|off | --jobs on|off | --windows on|off | --macos on|off | --linux-vm on|off\n(on a joined machine, takt machine set --jobs on|off with no machine acts on that one)"
	if len(args) < 2 || args[0] != "set" {
		fatal(errors.New(setUsage))
	}
	// No machine: this one, for --jobs on a joined machine.
	name, rest := args[1], args[2:]
	if strings.HasPrefix(name, "-") {
		name, rest = "", args[1:]
	}
	fs := flag.NewFlagSet("machine set", flag.ExitOnError)
	auto := fs.String("auto-sleep", "", "on or off: sleep it when idle for 30 minutes, wake it when queued work needs it")
	jobs := fs.String("jobs", "", "on or off: run jobs here, or run nothing here (its running jobs go back to the queue)")
	interactive := fs.String("interactive", "", "on or off: someone is using this machine, so Takt keeps 2 cores (1 on 4 or fewer) and 4 GB free and runs jobs at the lowest priority")
	windows := fs.String("windows", "", "on or off: run Windows jobs here in VMs (x86_64: Linux with KVM, or Windows with QEMU and the Windows Hypervisor Platform; off by default). Off stops its image build and deletes its Windows image")
	macos := fs.String("macos", "", "on or off: run macOS jobs here in VMs (a Mac; on by default)")
	linuxVM := fs.String("linux-vm", "", "on or off: run container jobs in this machine's Linux VM (a Mac, on by default; Windows in a WSL 2 distro of Takt's own, off by default)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, setUsage)
		fs.PrintDefaults()
	}
	_ = fs.Parse(rest)
	caps := []struct{ flag, key, label, v string }{
		{"--windows", "windows_vms", "Windows VMs", *windows},
		{"--macos", "macos_vms", "macOS VMs", *macos},
		{"--linux-vm", "linux_vm", "the Linux VM for containers", *linuxVM},
	}
	vals := map[string]string{"--auto-sleep": *auto, "--jobs": *jobs, "--interactive": *interactive}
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
	if name == "" && (*auto != "" || *interactive != "" || *windows != "" || *macos != "" || *linuxVM != "") {
		fatal(errors.New("name the machine: takt machine set <machine> ..."))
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
	if *jobs != "" {
		runStopUsing(stateDir, name, *jobs == "off")
	}
}

// runStopUsing stops using a machine (on) or uses it again; an empty name
// is this machine.
func runStopUsing(stateDir, name string, on bool) {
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
	fmt.Printf("takt: stopped using %s since %s: Takt runs nothing there and doesn't sleep or wake it; %s. takt machine set %s --jobs on lets it run jobs again\n",
		label, sched.SinceClock(m.PausedSince, time.Now()), requeued, m.Name)
}

// machineStateLine is a machine's state in takt status.
func machineStateLine(m model.Machine) string {
	state := "online"
	if m.LidClosed {
		state = "asleep since " + sched.SinceClock(m.AsleepSince, time.Now()) + " (lid closed)"
	} else if !m.Online {
		if m.Asleep() {
			state = "asleep since " + sched.SinceClock(m.AsleepSince, time.Now())
		} else if m.WaitingForLogin() {
			state = "waiting for login since " + sched.SinceClock(m.ShutDownAt, time.Now())
			if m.SystemService {
				state = "waiting for disk unlock since " + sched.SinceClock(m.ShutDownAt, time.Now())
			}
		} else if m.Off() {
			state = sched.OffState(m, time.Now())
		} else if !m.OfflineSince.IsZero() {
			state = "offline since " + sched.SinceClock(m.OfflineSince, time.Now())
		} else {
			state = "offline"
		}
		if m.Paused() {
			state += ", stopped"
		}
	} else if m.Paused() {
		state = "stopped since " + sched.SinceClock(m.PausedSince, time.Now())
	} else if st := m.MachineState(); st != model.StateReady {
		state = st
	}
	return state
}
