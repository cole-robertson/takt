package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/install"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/sysinstall"
	"takt.now/takt/internal/worker"
)

// A system install (internal/sysinstall): Takt's services start at boot as
// their own account, with no one logged in. takt setup and the join line
// make one when an administrator is at hand (sudo, once), and keep the
// per-user install with --user.

// asAdmin runs this takt again under sudo with args, and exits with its
// status. It returns only when sudo isn't there.
func asAdmin(args []string) {
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		return
	}
	exe, _ := os.Executable()
	cmd := exec.Command(sudo, append([]string{"--", exe}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			os.Exit(ee.ExitCode())
		}
		fatal(err)
	}
	os.Exit(0)
}

// systemSetup is takt setup on a machine that can have a system install:
// the coordinator and this machine's worker as Takt's account, from boot.
func systemSetup() {
	if os.Geteuid() != 0 {
		fmt.Println("takt: setting Takt up for the whole machine, so it runs from boot with no one logged in; this needs an administrator once (sudo). takt setup --user sets it up for you alone instead.")
		asAdmin([]string{"setup"})
		fatal(fmt.Errorf("sudo isn't installed: run takt setup as root, or takt setup --user to set Takt up for you alone"))
	}
	exe, _ := os.Executable()
	person := os.Getenv("SUDO_USER")
	sys, res, err := sysinstall.Install(sysinstall.Options{Coordinator: true, Person: person, Exe: exe, Out: os.Stdout})
	if err != nil {
		fatal(err)
	}
	report(sys, res)
	if _, err := os.Stat(filepath.Join(sys.State, "worker.json")); err != nil {
		if err := joinOwnWorker(sys.State); err != nil {
			fmt.Fprintf(os.Stderr, "takt: this machine's worker didn't join: %v (run sudo takt setup again once the coordinator is up)\n", err)
		}
	}
	setupContainersSlice(sys)
	if person != "" && person != "root" {
		installSkillsFor(person)
	}
	prog := "/usr/local/bin/takt"
	fmt.Println("\nAdd Takt's MCP server to your coding agents:")
	fmt.Printf("  Claude Code: claude mcp add takt -- %s mcp\n", prog)
	fmt.Printf("  Codex:       codex mcp add takt -- %s mcp\n", prog)
	fmt.Println("\nJoin your other machines: run `takt join-command` and run the line it prints on each (ssh -t <host> '<line>' works; it asks for sudo once).")
}

// report prints what an install did.
func report(sys paths.System, res sysinstall.Result) {
	for _, m := range res.Migrated {
		fmt.Println("takt: moved " + m)
	}
	fmt.Printf("takt: Takt runs for the whole machine as %s, from boot: state in %s, caches in %s, programs in %s\n", sys.Account, sys.State, sys.Cache, sys.Bin)
	if len(sys.Users) > 0 {
		fmt.Printf("takt: %s may use it (group %s): your agents reach it as before, and --here jobs run as you\n", strings.Join(sys.Users, ", "), sys.Account)
	}
	for _, n := range res.Notes {
		fmt.Println("takt: note: " + n)
	}
}

// setupContainersSlice puts container jobs in takt-containers.slice and lets
// Takt's account set its weights (Interactive mode), when polkit is there.
func setupContainersSlice(sys paths.System) {
	if _, err := os.Stat("/etc/polkit-1"); err != nil {
		return
	}
	_ = worker.RunSetupInteractive([]string{"--user", sys.Account})
}

// installSkillsFor installs the agent skill in person's home, as theirs.
func installSkillsFor(person string) {
	home, uid, gid, err := sysinstall.LookupPerson(person)
	if err != nil {
		return
	}
	written, err := install.InstallSkill(home, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "takt: the agent skill: %v\n", err)
		return
	}
	for _, p := range written {
		// The skill's folder and the agents' folders it made are theirs.
		for d := p; d != home && strings.HasPrefix(d, home); d = filepath.Dir(d) {
			_ = os.Lchown(d, uid, gid)
		}
		_ = filepath.WalkDir(p, func(q string, _ fs.DirEntry, err error) error {
			if err == nil {
				_ = os.Lchown(q, uid, gid)
			}
			return nil
		})
		fmt.Printf("Installed Takt agent skill: %s\n", p)
	}
}

// runSystem is `takt system`: install (what the join line runs under sudo)
// and add-user.
func runSystem(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: takt system install [--coordinator] [join flags] | takt system add-user <name>"))
	}
	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("system install", flag.ExitOnError)
		coordinator := fs.Bool("coordinator", false, "Run the coordinator here too")
		person := fs.String("person", os.Getenv("SUDO_USER"), "Who uses Takt here (default: who ran sudo)")
		url := fs.String("url", "", "Join: the coordinator's URL")
		urls := fs.String("urls", "", "Join: every address the coordinator answers at")
		token := fs.String("token", "", "Join: the token from takt join-command")
		pin := fs.String("pin", "", "Join: the coordinator's key pin")
		name := fs.String("name", "", "Join: this machine's name")
		_ = fs.Parse(args[1:])
		if os.Geteuid() != 0 {
			fatal(sysinstall.ErrNeedAdmin)
		}
		exe, _ := os.Executable()
		sys, res, err := sysinstall.Install(sysinstall.Options{Coordinator: *coordinator, Person: *person, Exe: exe, Out: os.Stdout})
		if err != nil {
			fatal(err)
		}
		report(sys, res)
		setupContainersSlice(sys)
		if *token != "" {
			join := []string{"join", "--url", *url, "--urls", *urls, "--pin", *pin, "--token", *token}
			if *name != "" {
				join = append(join, "--name", *name)
			}
			if code := worker.RunCLI(join); code != 0 {
				os.Exit(code)
			}
		}
		if *person != "" && *person != "root" {
			installSkillsFor(*person)
		}
	case "script":
		// The PowerShell that installs Takt for the whole Windows machine:
		// printed for an administrator's PowerShell to run, never written.
		fmt.Print(install.WindowsSystemScript)
	case "join-self":
		// Windows' installer, once the coordinator's service runs: this
		// machine's worker joins it over the socket.
		sys, ok := paths.SystemInstall()
		if !ok {
			fatal(fmt.Errorf("Takt isn't installed for the whole machine here"))
		}
		if err := joinOwnWorker(sys.State); err != nil {
			fatal(err)
		}
	case "add-user":
		if len(args) != 2 {
			fatal(fmt.Errorf("usage: sudo takt system add-user <name>"))
		}
		if os.Geteuid() != 0 {
			asAdmin([]string{"system", "add-user", args[1]})
		}
		if err := sysinstall.AddUser(args[1]); err != nil {
			fatal(err)
		}
		fmt.Printf("takt: %s may use Takt here; their sessions from the next login on are in group takt (their agents reach the coordinator at once)\n", args[1])
	default:
		fatal(fmt.Errorf("usage: takt system install [--coordinator] [join flags] | takt system add-user <name>"))
	}
}

// systemUninstall is takt uninstall on a system install.
func systemUninstall(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	keep := fs.Bool("keep-account", false, "Keep the takt account")
	remove := fs.Bool("remove-account", false, "Remove the takt account without asking")
	_ = fs.Parse(args)
	if os.Geteuid() != 0 {
		fmt.Println("takt: Takt runs for the whole machine here; removing it needs an administrator (sudo).")
		asAdmin(append([]string{"uninstall"}, args...))
		fatal(sysinstall.ErrNeedAdmin)
	}
	sys, _ := paths.SystemInstall()
	if !*keep && !*remove && isTerminal() {
		fmt.Printf("Remove the account %s too? [Y/n] ", sys.Account)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		*keep = strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "n")
	}
	if err := sysinstall.Uninstall(*keep, func(s string) { fmt.Println("takt: " + s) }); err != nil {
		fatal(err)
	}
	for _, p := range sys.Users {
		if home, _, _, err := sysinstall.LookupPerson(p); err == nil {
			for _, rel := range install.SkillTargets {
				if err := os.RemoveAll(filepath.Join(home, rel)); err == nil {
					_ = os.Remove(filepath.Dir(filepath.Join(home, rel)))
				}
			}
		}
	}
	fmt.Println("takt: the images Takt built stay in Docker: docker image prune -a removes those no container uses")
	fmt.Println("takt: Takt is gone from this machine. If it was a worker of another machine's coordinator, takt remove <machine> there forgets it.")
}

func isTerminal() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// setupWindowsSystem is takt setup on Windows: the PowerShell line that
// installs the coordinator and this machine's worker as Windows services,
// for an administrator's PowerShell (takt.exe registers no service itself).
func setupWindowsSystem(exe string) {
	if sys, ok := paths.SystemInstall(); ok && coordinatorRuns(sys.State) {
		fmt.Printf("\ntakt: Takt runs for the whole machine here (services takt-coordinator and takt-worker, as %s, from boot). To install this build again, run the line below as administrator.\n", sys.Account)
	}
	me := os.Getenv("USERDOMAIN") + `\` + os.Getenv("USERNAME")
	fmt.Printf("\nRun Takt for the whole machine, from boot with no one logged on, as an account of its own: in PowerShell run as administrator (once), run\n\n  %s\n\n", install.WindowsSystemSetupLine(exe, model.BuildVersion, me))
	fmt.Println("It makes the local account takt, moves your own Takt install (its Scheduled Tasks, worker key, database and caches) into %ProgramData%\\takt, and registers the services takt-coordinator and takt-worker. takt setup --user sets Takt up for you alone instead, at your logon.")
}

// uninstallWindowsSystem is takt uninstall on a Windows system install.
func uninstallWindowsSystem(exe string) {
	home, _ := os.UserHomeDir()
	var skills []string
	for _, rel := range install.SkillTargets {
		skills = append(skills, filepath.Join(home, filepath.FromSlash(rel)))
	}
	fmt.Printf("In PowerShell run as administrator, run this to remove Takt from this machine:\n\n  %s\n\n", install.WindowsSystemUninstallLine(exe, skills))
	fmt.Println("It removes Takt's services, %ProgramData%\\takt, its folder on the PATH and the account takt with its Linux VM (add -KeepAccount to keep the account). Windows features Takt's setup turned on (the Hypervisor Platform, the Virtual Machine Platform, WSL), Git for Windows and QEMU stay, as other programs may use them.")
	fmt.Println("A coordinator forgets a machine with takt remove <machine>; this one goes offline until then.")
}
