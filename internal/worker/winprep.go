package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"takt.now/takt/internal/gitship"
)

// A Windows machine's setup (takt setup on a Windows coordinator, or the
// PowerShell join line) checks what its jobs and VMs need and installs what
// is missing, as a Mac's setup installs Tart: as the user where it can
// (Git for Windows, and QEMU through Scoop), then in one elevated step,
// explained first, for what only an administrator can do (the Windows
// Hypervisor Platform and WSL 2's Virtual Machine Platform, QEMU through
// winget, the network adapter's wake settings). It never touches Defender.
// Run again, it changes nothing that is in place.

// winPrepState is what a Windows machine has, as its setup reads it.
type winPrepState struct {
	Arch          string
	Git           bool
	Winget, Scoop bool
	WHPX          whpxHost
	WSL           wslHost
	// WakeFix is the administrator's commands that let a magic packet wake
	// it (power.WindowsWake's fix), one a line; "" when it needs none or
	// none is a command (Wi-Fi only, say).
	WakeFix string
	// System: Takt runs for the whole machine (paths.System), as a service
	// account: what it needs goes in for every user, never per user.
	System bool
}

// winPrepStep is one thing the setup does.
type winPrepStep struct {
	What string   // "Git for Windows"
	Why  string   // what needs it
	Argv []string // run as the user (User steps)
	PS   string   // a PowerShell line, run elevated (Admin steps)
	// Fix is the command a person runs when the step failed; IfFails is
	// what a failure means when it is no fault (nothing to fix).
	Fix, IfFails string
	// IfPartly is what the step says when it failed with partlyDone: it
	// did what it could another way, and a person may have one more step.
	IfPartly string
	// WithoutWinget is what a winget step left out when the elevated step
	// found no winget (noWinget), as setup words it when it plans none.
	WithoutWinget string
}

// noWinget is the failure of a winget step that found no winget: a fresh
// Windows may have none yet, or none for the administrator.
const noWinget = "no winget"

// partlyDone is the failure a step reports when its own way failed and it
// did part of its work another way (IfPartly says what is left).
const partlyDone = "partly done"

// winPrep is what a Windows machine's setup does: User steps as the user,
// Admin steps in the one elevated step, and what it leaves out and why.
// Restart says Windows must restart before what the Admin steps turn on
// works.
type winPrep struct {
	User, Admin []winPrepStep
	Skip        []string
	Restart     bool
}

func (p winPrep) empty() bool { return len(p.User)+len(p.Admin) == 0 && !p.Restart }

// windowsRebootPendingKey is the registry key (under HKLM) Windows keeps
// while a feature it turned on waits for a restart.
const windowsRebootPendingKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`

// restartAskedName is the file in Takt's state folder setup writes when it
// asks for a restart of Windows: until Windows restarts, what waits for it
// says so, instead of the commands that would only ask for it again.
const restartAskedName = "windows-restart-asked"

// recordRestartAsked notes in stateDir that setup asked for a restart now.
func recordRestartAsked(stateDir string) {
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.WriteFile(filepath.Join(stateDir, restartAskedName), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
}

// restartAskedSince says whether setup asked, in stateDir, for a restart
// that hasn't happened: it asked after Windows last started (at boot).
func restartAskedSince(stateDir string, boot time.Time) bool {
	st, err := os.Stat(filepath.Join(stateDir, restartAskedName))
	return err == nil && !boot.IsZero() && st.ModTime().After(boot)
}

// WindowsRebootPendingPS is that, as PowerShell's Test-Path reads it.
const WindowsRebootPendingPS = `Test-Path 'HKLM:\` + windowsRebootPendingKey + `'`

// items are what p installs or turns on, as a plan a person reads before
// they approve it: "QEMU (it runs Windows jobs' VMs)".
func (p winPrep) items() []string {
	var out []string
	for _, st := range append(append([]winPrepStep{}, p.User...), p.Admin...) {
		out = append(out, st.What+" ("+st.Why+")")
	}
	return out
}

// wslPartly is what setup says when neither WSL's installer nor winget
// installed WSL, and only its Windows features are on: after the restart,
// WSL asks to be updated, which needs an administrator. The step itself is
// said once, in the installer's summary (windowsSteps), and by takt doctor
// after the restart.
const wslPartly = "WSL's installer couldn't install WSL here, so Takt turned its Windows features on instead"

// gitWithoutWinget is what setup says when it can't install Git for
// Windows: winget is missing, or not yet usable (a new Windows registers
// it for a user a few minutes after their first sign-in).
const gitWithoutWinget = "Git for Windows (jobs get their code with it): winget isn't available here yet, so install Git for Windows from https://git-scm.com, then run takt doctor"

// qemuWithoutInstaller is what setup says when nothing here can install
// QEMU: the same words for a per-user and a whole-machine install.
const qemuWithoutInstaller = "QEMU (it runs Windows jobs' VMs): no winget or Scoop here; " + qemuSiteFix

// wingetFlags install from winget's own source: on a new Windows the
// Microsoft Store source often fails (a certificate error), and winget
// then refuses to choose between the sources that answered.
const wingetFlags = "-e --source winget --silent --accept-package-agreements --accept-source-agreements --disable-interactivity"

// wingetLicenceLines matches the licence notice winget prints for every
// package it installs, the same two lines each time (Git for Windows, then
// QEMU): nothing to act on in setup's output.
const wingetLicenceLines = `^\s*(This application is licensed to you by its owner|Microsoft is not responsible for, nor does it grant any licenses to)`

// wingetReadable is PowerShell that runs a winget command line and prints
// what it says without its progress bars and spinners, which come out as
// mojibake in Windows PowerShell, and without its licence notice; its exit
// code stays. Without winget it fails with noWinget, never PowerShell's
// own error about the name.
func wingetReadable(cmd string) string {
	return "if (-not (Get-Command winget -ErrorAction SilentlyContinue)) { throw '" + noWinget + "' }; [Console]::OutputEncoding = [Text.Encoding]::UTF8; " + cmd +
		` 2>&1 | ForEach-Object { "$_" } | Where-Object { $_ -notmatch '[\u2580-\u259F]' -and $_ -notmatch '^\s*[-\\|/]?\s*$' -and $_ -notmatch '` + wingetLicenceLines + `' } | Write-Host`
}

// planWindowsPrep says what a Windows machine with s needs done.
func planWindowsPrep(s winPrepState) winPrep {
	var p winPrep
	if !s.Git {
		if s.Winget && s.System {
			p.Admin = append(p.Admin, winPrepStep{What: "Git for Windows", Why: "jobs get their code with it",
				PS: wingetReadable("winget install --id Git.Git --scope machine " + wingetFlags), Fix: gitship.WindowsInstallCommand(true), WithoutWinget: gitWithoutWinget})
		} else if s.Winget {
			p.User = append(p.User, winPrepStep{What: "Git for Windows, for you only", Why: "jobs get their code with it",
				Argv: append([]string{"winget", "install", "--id", "Git.Git", "--scope", "user"}, strings.Fields(wingetFlags)...), Fix: gitship.WindowsInstallCommand(false)})
		} else {
			p.Skip = append(p.Skip, gitWithoutWinget)
		}
	}
	// Virtualization off in the firmware stops both kinds of VM, and only
	// the person at the machine can turn it on.
	if s.WHPX.Known && !s.WHPX.Hypervisor && !s.WHPX.OtherHypervisor && !s.WHPX.FirmwareVirt {
		p.Skip = append(p.Skip, "Windows VMs and the Linux VM: virtualization is off in the firmware; "+firmwareFix+", then run this again")
	} else {
		if s.Arch == "amd64" {
			planWHPX(&p, s)
		} else {
			p.Skip = append(p.Skip, "Windows VMs: they need an x86_64 machine")
		}
		planWSL(&p, s)
	}
	for _, line := range strings.Split(s.WakeFix, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "powercfg") || strings.HasPrefix(line, "Enable-NetAdapterPowerManagement") {
			p.Admin = append(p.Admin, winPrepStep{What: "wake-on-LAN settings", Why: "Takt can put this machine to sleep when idle and wake it for work", PS: quietPS(line),
				// A machine whose adapters can't wake it (a VM, Wi-Fi only)
				// refuses the setting even to an administrator.
				IfFails: "no network adapter here can wake this machine, so Takt won't put it to sleep when idle"})
		}
	}
	return p
}

func planWHPX(p *winPrep, s winPrepState) {
	h := s.WHPX
	switch {
	case !h.Platform:
		p.Admin = append(p.Admin, winPrepStep{What: "the Windows Hypervisor Platform feature", Why: "Windows jobs run in fresh VMs on it",
			// -NoRestart warns that it suppressed the restart, which the
			// report asks for in its own words.
			PS: "Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All -NoRestart -WarningAction SilentlyContinue | Out-Null"})
		p.Restart = true
	case !h.Hypervisor:
		p.Restart = true // on, but its hypervisor starts with Windows
	}
	if h.QEMU == "" {
		switch {
		case s.Scoop && !s.System:
			p.User = append(p.User, winPrepStep{What: "QEMU, through Scoop", Why: "it runs Windows jobs' VMs", Argv: []string{"scoop", "install", "qemu"}})
		case s.Winget:
			scope := ""
			if s.System {
				scope = " --scope machine" // for the service account: never in the administrator's own profile
			}
			p.Admin = append(p.Admin, winPrepStep{What: "QEMU", Why: "it runs Windows jobs' VMs", PS: wingetReadable("winget install --id SoftwareFreedomConservancy.QEMU " + wingetFlags + scope), Fix: qemuWingetFix, WithoutWinget: qemuWithoutInstaller})
		default:
			p.Skip = append(p.Skip, qemuWithoutInstaller)
		}
	}
}

func planWSL(p *winPrep, s winPrepState) {
	w := s.WSL
	switch {
	case !w.Exe:
		p.Skip = append(p.Skip, "the Linux VM (WSL 2), where container jobs run: this Windows has no WSL; update Windows")
	case !w.Installed || w.VMP == 2 || w.WSL2Problem != "":
		p.Admin = append(p.Admin, winPrepStep{What: "WSL 2 and the Virtual Machine Platform feature", Why: "container jobs run in a Linux VM of Takt's own in it",
			// The inbox WSL of an older Windows knows no --no-distribution,
			// and the stub of a newer one may fail to fetch WSL (seen on a
			// fresh Windows 11): its features are turned on directly then,
			// and WSL itself comes from winget's own source, so the one
			// restart finishes it. Without that, the inbox wsl.exe asks
			// after the restart to be updated (wsl --update, as
			// administrator), and the report says so. What wsl.exe and
			// winget print is captured, never shown raw: Takt says what it
			// means.
			PS: "$wsl = @(" + wslCaptured("wsl.exe --install --no-distribution") + "); if ($LASTEXITCODE -ne 0) { $global:LASTEXITCODE = 0; " +
				"Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Windows-Subsystem-Linux, VirtualMachinePlatform -All -NoRestart -WarningAction SilentlyContinue -ErrorAction Stop | Out-Null; " +
				"$got = $false; if (Get-Command winget -ErrorAction SilentlyContinue) { $null = & winget install --id Microsoft.WSL " + wingetFlags + " 2>&1; $got = $LASTEXITCODE -eq 0 }; " +
				"$global:LASTEXITCODE = 0; if (-not $got) { throw '" + partlyDone + "' } }",
			Fix:      wslInstallFix,
			IfPartly: wslPartly})
		p.Restart = true
	case w.VMP == 1 && w.Known && !w.Hypervisor:
		p.Restart = true
	}
}

// prepReport says how a Windows machine's setup went: what failed, with
// the command that fixes it; what works only after a restart; and what is
// still missing. p is the plan it ran, failed what failed in it (by What,
// with why), after the plan for the machine as it is now.
func prepReport(p, after winPrep, failed map[string]string) []string {
	var out []string
	steps := map[string]winPrepStep{}
	for _, st := range append(append([]winPrepStep{}, p.User...), p.Admin...) {
		steps[st.What] = st
		why, bad := failed[st.What]
		switch {
		case !bad:
		case why == noWinget && st.WithoutWinget != "":
			out = append(out, "takt: left out: "+st.WithoutWinget)
		case why == partlyDone && st.IfPartly != "":
			out = append(out, "takt: "+st.IfPartly)
		case st.IfFails != "":
			out = append(out, "takt: "+st.IfFails)
		case st.Fix != "":
			out = append(out, fmt.Sprintf("takt: %s didn't install (%s). Install it yourself: %s", st.What, why, st.Fix))
		default:
			out = append(out, fmt.Sprintf("takt: %s didn't install (%s)", st.What, why))
		}
	}
	var later []string
	for _, st := range append(append([]winPrepStep{}, after.User...), after.Admin...) {
		if _, said := failed[st.What]; said || steps[st.What].IfFails != "" {
			continue
		}
		if _, ran := steps[st.What]; ran && p.Restart {
			later = append(later, st.What)
			continue
		}
		out = append(out, fmt.Sprintf("takt: still missing: %s (%s)", st.What, st.Why))
	}
	if len(later) > 0 {
		out = append(out, "takt: works after a restart of Windows: "+strings.Join(later, ", "))
	}
	for _, s := range after.Skip {
		if line := "takt: left out: " + s; !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out
}

// quietPS is PowerShell that runs ps and keeps what it prints, for a step
// whose failure Takt words itself (IfFails): powercfg's "You do not have
// permission to enable or disable device wake" on a machine whose adapters
// can't wake it. Any error fails the step, and the exit code stays.
func quietPS(ps string) string {
	return "$null = & { $ErrorActionPreference = 'Stop'; " + ps + " } 2>&1"
}

// wslCaptured is PowerShell that runs a wsl.exe command line and gives
// what it says as readable lines, for the caller to keep. The stub that
// installs WSL, and the inbox WSL, write UTF-16 whatever WSL_UTF8 says,
// which Windows PowerShell reads in the console's code page: every letter
// followed by a NUL. The NULs and the blank lines they leave go; its exit
// code stays.
func wslCaptured(cmd string) string {
	return cmd + ` 2>&1 | ForEach-Object { "$_" -replace '\x00', '' } | Where-Object { $_.Trim() }`
}

// adminScript is the PowerShell the elevated step runs: each step in turn,
// each one's outcome a line in result.
func adminScript(steps []winPrepStep, result string) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Continue'\r\n")
	b.WriteString("$env:WSL_UTF8 = '1'\r\n") // wsl.exe writes UTF-16 otherwise
	b.WriteString("$result = " + q(result) + "\r\n")
	b.WriteString("Set-Content -Path $result -Value '' -Encoding UTF8\r\n")
	for _, s := range steps {
		b.WriteString("Write-Host " + q("takt: "+s.What+"...") + "\r\n")
		b.WriteString("try { $global:LASTEXITCODE = 0; " + s.PS + "; if ($LASTEXITCODE -ne 0) { throw \"exit $LASTEXITCODE\" }; Add-Content -Path $result -Value " + q("ok\t"+s.What) + " }\r\n")
		b.WriteString("catch { Add-Content -Path $result -Value (" + q("failed\t"+s.What+"\t") + " + $_.Exception.Message) }\r\n")
	}
	return b.String()
}
