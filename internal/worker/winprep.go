package worker

import (
	"strings"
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
}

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

// gitWithoutWinget is what setup says when it can't install Git for
// Windows: winget is missing, or not yet usable (a new Windows registers
// it for a user a few minutes after their first sign-in).
const gitWithoutWinget = "Git for Windows (jobs get their code with it): winget isn't available here yet, so install Git for Windows from https://git-scm.com, then run takt doctor"

const wingetFlags = "-e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity"

// planWindowsPrep says what a Windows machine with s needs done.
func planWindowsPrep(s winPrepState) winPrep {
	var p winPrep
	if !s.Git {
		if s.Winget && s.System {
			p.Admin = append(p.Admin, winPrepStep{What: "Git for Windows", Why: "jobs get their code with it",
				PS: "winget install --id Git.Git --scope machine " + wingetFlags})
		} else if s.Winget {
			p.User = append(p.User, winPrepStep{What: "Git for Windows, for you only", Why: "jobs get their code with it",
				Argv: append([]string{"winget", "install", "--id", "Git.Git", "--scope", "user"}, strings.Fields(wingetFlags)...)})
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
			p.Admin = append(p.Admin, winPrepStep{What: "wake-on-LAN settings", Why: "Takt can put this machine to sleep when idle and wake it for work", PS: line})
		}
	}
	return p
}

func planWHPX(p *winPrep, s winPrepState) {
	h := s.WHPX
	switch {
	case !h.Platform:
		p.Admin = append(p.Admin, winPrepStep{What: "the Windows Hypervisor Platform feature", Why: "Windows jobs run in fresh VMs on it",
			PS: "Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All -NoRestart | Out-Null"})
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
			p.Admin = append(p.Admin, winPrepStep{What: "QEMU", Why: "it runs Windows jobs' VMs", PS: "winget install --id SoftwareFreedomConservancy.QEMU " + wingetFlags + scope})
		default:
			p.Skip = append(p.Skip, "QEMU (it runs Windows jobs' VMs): no winget or Scoop here; "+qemuSiteFix)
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
			// The inbox WSL of an older Windows knows no --no-distribution:
			// its features are turned on directly then, and the worker says
			// after the restart if WSL still wants wsl --update.
			PS: wslReadable("wsl.exe --install --no-distribution") + "; if ($LASTEXITCODE -ne 0) { $global:LASTEXITCODE = 0; Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Windows-Subsystem-Linux, VirtualMachinePlatform -All -NoRestart | Out-Null }"})
		p.Restart = true
	case w.VMP == 1 && w.Known && !w.Hypervisor:
		p.Restart = true
	}
}

// wslReadable is PowerShell that runs a wsl.exe command line and prints
// what it says readably. The stub that installs WSL, and the inbox WSL,
// write UTF-16 whatever WSL_UTF8 says, which Windows PowerShell reads in
// the console's code page: every letter followed by a NUL, shown as a
// space. The NULs and the blank lines they leave go; its exit code stays.
func wslReadable(cmd string) string {
	return cmd + ` 2>&1 | ForEach-Object { "$_" -replace '\x00', '' } | Where-Object { $_.Trim() } | Write-Host`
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
