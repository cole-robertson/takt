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

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/install"
	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/power"
)

// readWindowsPrepState reads what this machine has now, afresh.
func readWindowsPrepState() winPrepState {
	s := winPrepState{Arch: runtime.GOARCH, WHPX: detectWHPXHostFresh(true), WSL: detectWSLHostFresh(true)}
	_, err := exec.LookPath("git")
	s.Git = err == nil || gitBinDir() != ""
	s.Winget, s.Scoop = s.WHPX.Winget, s.WHPX.Scoop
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
	for _, st := range p.User {
		fmt.Fprintf(out, "takt: installing %s (%s)\n", st.What, st.Why)
		cmd := exec.Command(st.Argv[0], st.Argv[1:]...)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(out, "takt: installing %s failed: %v (%s)\n", st.What, err, strings.Join(st.Argv, " "))
		}
	}
	if len(p.Admin) > 0 {
		runAdminSteps(out, p.Admin)
	}
	after := planWindowsPrep(readWindowsPrepState())
	for _, st := range append(after.User, after.Admin...) {
		if p.Restart {
			fmt.Fprintf(out, "takt: not there until Windows restarts, or failed above: %s (%s)\n", st.What, st.Why)
			continue
		}
		fmt.Fprintf(out, "takt: still missing: %s (%s)\n", st.What, st.Why)
	}
	for _, s := range after.Skip {
		fmt.Fprintln(out, "takt: left out: "+s)
	}
	if p.Restart || after.Restart {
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
func runAdminSteps(out io.Writer, steps []winPrepStep) {
	fmt.Fprintln(out, "\ntakt: one step needs an administrator. Windows asks you once (User Account Control) to let it:")
	for _, st := range steps {
		fmt.Fprintf(out, "  - turn on or install %s: %s\n", st.What, st.Why)
	}
	fmt.Fprintln(out, "  Takt doesn't change anything else, Windows Defender included.")
	dir, err := os.MkdirTemp("", "takt-setup-")
	if err != nil {
		fmt.Fprintln(out, "takt:", err)
		return
	}
	script, result := filepath.Join(dir, "setup.ps1"), filepath.Join(dir, "result.txt")
	if err := os.WriteFile(script, []byte(adminScript(steps, result)), 0o600); err != nil {
		fmt.Fprintln(out, "takt:", err)
		return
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
			return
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
			fmt.Fprintf(out, "takt: %s failed: %s\n", f[1], strings.Join(f[2:], " "))
		}
	}
	if done == 0 && runErr != nil || len(raw) == 0 {
		fmt.Fprintf(out, "takt: the administrator step didn't run (%v). Run it yourself in PowerShell as administrator:\n\n  powershell -NoProfile -ExecutionPolicy Bypass -File \"%s\"\n\nthen run this again.\n", runErr, script)
		return // the script stays for that
	}
	_ = os.RemoveAll(dir)
}
