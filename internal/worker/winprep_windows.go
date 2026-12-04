//go:build windows

package worker

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/install"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/power"
)

// WindowsSetupPlan is what PrepareWindows would install or turn on here,
// for the whole machine when system, one item a line, and whether Windows
// must restart after it: what the installer says before it asks for an
// administrator; skip is what it leaves out, and why.
func WindowsSetupPlan(system bool) (items, skip []string, restart bool) {
	s := readWindowsPrepState()
	s.System = system
	p := planWindowsPrep(s)
	return p.items(), p.Skip, p.Restart
}

// WindowsRestartPending says whether Windows waits for a restart to finish
// turning a feature on (what setup's WSL 2 and Hypervisor Platform need):
// Windows' own flag says so, or setup asked for one since Windows started.
func WindowsRestartPending() bool {
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, windowsRebootPendingKey, registry.QUERY_VALUE); err == nil {
		k.Close()
		return true
	}
	boot := time.Now().Add(-windows.DurationSinceBoot())
	return restartAskedSince(paths.StateDir(), boot)
}

// PublicNetworks names the networks this machine is on that Windows calls
// Public, where Windows Firewall keeps a coordinator's port closed to the
// fleet's other machines (Takt's rules are for private networks only).
func PublicNetworks() []string {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"[Console]::OutputEncoding = [Text.Encoding]::UTF8; Get-NetConnectionProfile -ErrorAction SilentlyContinue | Where-Object { $_.NetworkCategory -eq 'Public' } | ForEach-Object { $_.Name }")
	hideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names
}

// WSLMissing says whether WSL itself isn't installed here, only wsl.exe's
// stub that offers to install it (asked nothing: it waits for a key).
func WSLMissing() bool { return !wslServicePresent() }

// readWindowsPrepState reads what this machine has now, afresh.
func readWindowsPrepState() winPrepState {
	s := winPrepState{Arch: runtime.GOARCH, WHPX: detectWHPXHostFresh(true), WSL: detectWSLHostFresh(true)}
	s.Git = gitship.FindGit() || gitBinDir() != ""
	// Setup runs as the person installing, whose winget is what installs
	// for the machine; the host check's guess for a service account (it
	// has none of its own) would plan a winget step with no winget here.
	_, err := exec.LookPath("winget")
	s.Winget, s.Scoop = err == nil, s.WHPX.Scoop
	_, s.System = paths.SystemInstall()
	if info := power.Detect(); info != nil && !info.Wakeable {
		s.WakeFix = info.Fix
	}
	return s
}

// PrepareWindows is a Windows machine's setup: it installs what this
// machine's jobs and VMs need and lacks, as planWindowsPrep says, asking
// for administrator approval once, after saying what for. It reports
// whether Windows must restart.
func PrepareWindows(out io.Writer) (restart bool) {
	s := readWindowsPrepState()
	p := planWindowsPrep(s)
	if p.empty() {
		fmt.Fprintln(out, "takt: this machine has what its jobs and VMs need")
		for _, s := range p.Skip {
			fmt.Fprintln(out, "takt: left out: "+s)
		}
		return false
	}
	failed := map[string]string{}
	for _, st := range p.User {
		fmt.Fprintf(out, "takt: installing %s (%s)\n", st.What, st.Why)
		cmd := exec.Command(st.Argv[0], st.Argv[1:]...)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Run(); err != nil {
			failed[st.What] = err.Error()
		}
	}
	if len(p.Admin) > 0 {
		for what, why := range runAdminSteps(out, p.Admin) {
			failed[what] = why
		}
	}
	after := planWindowsPrep(readWindowsPrepState())
	for _, l := range prepReport(p, after, failed) {
		fmt.Fprintln(out, l)
	}
	if p.Restart || after.Restart {
		recordRestartAsked(paths.StateDir())
		when := "starts at your next logon"
		if s.System {
			when = "starts with Windows" // a service of a system install
		}
		fmt.Fprintf(out, "takt: restart Windows to finish: what was turned on works after it. This machine's worker %s, checks again, and takt status on the coordinator says what is still missing.\n", when)
		return true
	}
	return false
}

// runAdminSteps runs steps in one elevated PowerShell: here when this
// process is elevated already, else through one User Account Control
// prompt, said beforehand.
func runAdminSteps(out io.Writer, steps []winPrepStep) (failed map[string]string) {
	failed = map[string]string{}
	if windows.GetCurrentProcessToken().IsElevated() {
		fmt.Fprintln(out, "\ntakt: setting up what this machine's jobs and VMs need, as administrator:")
	} else {
		fmt.Fprintln(out, "\ntakt: one step needs an administrator. Windows asks you once (User Account Control) to let it:")
	}
	for _, st := range steps {
		fmt.Fprintf(out, "  - turn on or install %s: %s\n", st.What, st.Why)
	}
	fmt.Fprintln(out, "  Takt doesn't change anything else, Windows Defender included.")
	notRun := func(why string) map[string]string {
		for _, st := range steps {
			failed[st.What] = why
		}
		return failed
	}
	dir, err := os.MkdirTemp("", "takt-setup-")
	if err != nil {
		fmt.Fprintln(out, "takt:", err)
		return notRun(err.Error())
	}
	script, result := filepath.Join(dir, "setup.ps1"), filepath.Join(dir, "result.txt")
	if err := os.WriteFile(script, []byte(adminScript(steps, result)), 0o600); err != nil {
		fmt.Fprintln(out, "takt:", err)
		return notRun(err.Error())
	}
	args := []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}
	var cmd *exec.Cmd
	if windows.GetCurrentProcessToken().IsElevated() {
		cmd = exec.Command("powershell.exe", args...)
	} else {
		// One prompt, brought up from this console and given up on after
		// a few minutes (install.WindowsElevated); the script it runs is
		// the one above.
		elevate := filepath.Join(dir, "elevate.ps1")
		run := "& '" + strings.ReplaceAll(script, "'", "''") + "'"
		if err := os.WriteFile(elevate, []byte(install.WindowsElevated(run, "turn on what this machine's jobs and VMs need", "Run takt worker prepare-windows to try again.")), 0o600); err != nil {
			fmt.Fprintln(out, "takt:", err)
			return notRun(err.Error())
		}
		cmd = exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", elevate)
	}
	cmd.Stdout, cmd.Stderr = out, out
	runErr := cmd.Run()
	raw, _ := os.ReadFile(result)
	lines := strings.Split(strings.TrimSpace(strings.TrimPrefix(string(raw), "\xef\xbb\xbf")), "\n")
	done := 0
	for _, l := range lines {
		f := strings.Split(strings.TrimSpace(l), "\t")
		switch {
		case f[0] == "ok":
			done++
		case f[0] == "failed" && len(f) >= 2:
			failed[f[1]] = strings.Join(f[2:], " ")
		}
	}
	if done == 0 && runErr != nil || len(raw) == 0 {
		fmt.Fprintf(out, "takt: the administrator step didn't run (%v). Run it yourself in PowerShell as administrator:\n\n  powershell -NoProfile -ExecutionPolicy Bypass -File \"%s\"\n\nthen run this again.\n", runErr, script)
		return notRun("the administrator step didn't run") // the script stays for that
	}
	_ = os.RemoveAll(dir)
	return failed
}
