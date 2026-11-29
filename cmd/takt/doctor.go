package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/pkgmap"
	taktssh "takt.now/takt/internal/ssh"
	"takt.now/takt/internal/worker"
)

func runDoctor(stateDir string, args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	fix := fs.Bool("fix", false, "Install missing tools where no sudo is required (macOS Homebrew); print install line elsewhere")
	toolsFlag := fs.String("tools", "", "Comma-separated tools to check (defaults to takt.toml requires)")
	_ = fs.Parse(args)

	targetMachine := ""
	if fs.NArg() > 0 {
		targetMachine = fs.Arg(0)
	}

	var required []string
	if *toolsFlag != "" {
		for _, t := range strings.Split(*toolsFlag, ",") {
			if t = strings.TrimSpace(t); t != "" {
				required = append(required, t)
			}
		}
	} else {
		cwd, _ := os.Getwd()
		if cfg, _, err := config.FindAndLoad(cwd); err == nil && cfg != nil {
			required = cfg.Requires
		}
	}

	if len(required) == 0 {
		fmt.Println("takt doctor: no tools required (set requires = [...] in takt.toml or pass --tools)")
		return
	}

	var machines []model.Machine
	st, err := coord.NewClient(stateDir).Status(context.Background())
	if err == nil && len(st.Machines) > 0 {
		for _, ms := range st.Machines {
			if targetMachine != "" && ms.Name != targetMachine && ms.Hostname != targetMachine {
				continue
			}
			machines = append(machines, ms.Machine)
		}
	} else if targetMachine == "" || targetMachine == "local" {
		machines = []model.Machine{worker.Probe("local", "local")}
	} else {
		fatal(fmt.Errorf("coordinator unreachable: %w", err))
	}

	if len(machines) == 0 {
		fatal(fmt.Errorf("machine %q not found", targetMachine))
	}

	anyMissing := false
	for _, m := range machines {
		if checkAndReportMachine(m, required, *fix) {
			anyMissing = true
		}
	}
	if anyMissing {
		os.Exit(1)
	}
}

func doctorMachineLabel(m model.Machine) string {
	if m.SSHHost == "local" || m.Name == "local" {
		if m.Hostname != "" {
			return m.Hostname + " (local)"
		}
		return "local"
	}
	return m.Name
}

// checkAndReportMachine prints a one-line status for m against required tools.
// Returns true if any tool is still missing after optional --fix.
func checkAndReportMachine(m model.Machine, required []string, fix bool) bool {
	label := doctorMachineLabel(m)
	if !m.Online {
		fmt.Printf("  %-22s offline (skipped)\n", label)
		return false
	}
	var missing []string
	for _, tool := range required {
		if !m.HasTool(tool) {
			missing = append(missing, tool)
		}
	}
	// Dynamically check any tools not in the default probe list against the worker's live login PATH.
	if len(missing) > 0 {
		var live map[string]bool
		if m.SSHHost == "" || m.SSHHost == "local" {
			live = map[string]bool{}
			for _, t := range worker.CheckTools(missing) {
				live[t] = true
			}
		} else {
			pool := taktssh.NewPool("")
			pool.SetTargetOS(m.SSHHost, m.OS)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if res, err := pool.CheckTools(ctx, m.SSHHost, missing); err == nil {
				live = map[string]bool{}
				for _, t := range res {
					live[t] = true
				}
			}
			cancel()
			pool.Close()
		}
		if len(live) > 0 {
			var stillMissing []string
			for _, tool := range missing {
				if !live[tool] {
					stillMissing = append(stillMissing, tool)
				}
			}
			missing = stillMissing
		}
	}
	if len(missing) == 0 {
		fmt.Printf("  %-22s ok (%d/%d tools)\n", label, len(required), len(required))
		return false
	}

	cmdLine := pkgmap.InstallCommand(missing, m.OS, m.PkgManager)
	fmt.Printf("  %-22s missing: %s\n", label, strings.Join(missing, ", "))

	if fix && m.OS == "darwin" && (m.PkgManager == "" || m.PkgManager == "brew") {
		formulae, casks := pkgmap.BrewPackages(missing)
		if err := runBrewInstall(m, formulae, casks); err != nil {
			fmt.Printf("    brew install failed: %v\n", err)
			fmt.Printf("    run manually: %s\n", cmdLine)
			return true
		}
		fmt.Printf("    installed via Homebrew on %s\n", label)
		return false
	}

	if m.SSHHost != "" && m.SSHHost != "local" {
		fmt.Printf("    install on %s: ssh %s %q\n", m.Name, m.SSHHost, cmdLine)
	} else {
		fmt.Printf("    install: %s\n", cmdLine)
	}
	return true
}

func runBrewInstall(m model.Machine, formulae, casks []string) error {
	var cmds []string
	if len(formulae) > 0 {
		cmds = append(cmds, "brew install "+strings.Join(formulae, " "))
	}
	if len(casks) > 0 {
		cmds = append(cmds, "brew install --cask "+strings.Join(casks, " "))
	}
	if len(cmds) == 0 {
		return nil
	}
	full := strings.Join(cmds, " && ")
	ctx := context.Background()
	var c *exec.Cmd
	if m.SSHHost == "" || m.SSHHost == "local" {
		c = exec.CommandContext(ctx, "sh", "-c", full)
	} else {
		c = exec.CommandContext(ctx, "ssh", m.SSHHost, "PATH=/opt/homebrew/bin:/usr/local/bin:$PATH "+full)
	}
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}

// doctorAfterAdd runs a quick check on a newly added machine if takt.toml declares requires.
func doctorAfterAdd(m model.Machine) {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	cfg, _, err := config.FindAndLoad(cwd)
	if err != nil || cfg == nil || len(cfg.Requires) == 0 {
		return
	}
	fmt.Printf("Checking takt.toml requires (%d tools) on %s:\n", len(cfg.Requires), m.Name)
	checkAndReportMachine(m, cfg.Requires, false)
}
