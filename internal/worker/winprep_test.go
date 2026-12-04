package worker

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func prepWhats(steps []winPrepStep) string {
	var w []string
	for _, s := range steps {
		w = append(w, s.What)
	}
	return strings.Join(w, ", ")
}

// A bare Windows machine gets Git as the user, and the rest in the one
// administrator step, then a restart.
func TestWindowsPrepOnABareMachine(t *testing.T) {
	p := planWindowsPrep(winPrepState{
		Arch: "amd64", Winget: true,
		WHPX:    whpxHost{Known: true, FirmwareVirt: true},
		WSL:     wslHost{Exe: true},
		WakeFix: "powercfg /deviceenablewake \"Intel Ethernet\"\nEnable-NetAdapterPowerManagement -Name 'Ethernet' -WakeOnMagicPacket",
	})
	if got := prepWhats(p.User); got != "Git for Windows, for you only" {
		t.Errorf("as the user: %s", got)
	}
	for _, want := range []string{"the Windows Hypervisor Platform feature", "QEMU", "WSL 2 and the Virtual Machine Platform feature", "wake-on-LAN settings"} {
		if !strings.Contains(prepWhats(p.Admin), want) {
			t.Errorf("administrator step lacks %s: %s", want, prepWhats(p.Admin))
		}
	}
	if !p.Restart || len(p.Skip) != 0 {
		t.Errorf("restart %v, left out %q", p.Restart, p.Skip)
	}
	if s := adminScript(p.Admin, `C:\t\result.txt`); !strings.Contains(s, `wsl.exe --install --no-distribution 2>&1 | ForEach-Object { "$_" -replace '\x00', '' }`) {
		t.Errorf("WSL's UTF-16 output isn't made readable:\n%s", s)
	}
	if strings.Contains(adminScript(p.Admin, `C:\t\result.txt`), "Defender") || strings.Contains(adminScript(p.Admin, `C:\t\result.txt`), "MpPreference") {
		t.Error("the administrator step touches Defender")
	}
}

// With everything in place it does nothing; Scoop brings QEMU as the user;
// virtualization off in the firmware leaves the VMs out with the fix.
func TestWindowsPrepIsIdempotentAndSkipsWhatTheHardwareCant(t *testing.T) {
	all := winPrepState{Arch: "amd64", Git: true, Winget: true,
		WHPX: whpxHost{Platform: true, Hypervisor: true, QEMU: `C:\Program Files\qemu\qemu-system-x86_64.exe`},
		WSL:  wslHost{Exe: true, Installed: true, VMP: 1, Hypervisor: true, Known: true}}
	if p := planWindowsPrep(all); !p.empty() || len(p.Skip) != 0 {
		t.Fatalf("a machine with everything: %+v", p)
	}
	scoop := all
	scoop.WHPX.QEMU, scoop.Scoop = "", true
	if p := planWindowsPrep(scoop); prepWhats(p.User) != "QEMU, through Scoop" || len(p.Admin) != 0 {
		t.Fatalf("QEMU through Scoop: %+v", p)
	}
	off := winPrepState{Arch: "amd64", Git: true, Winget: true, WHPX: whpxHost{Known: true}, WSL: wslHost{Exe: true}}
	p := planWindowsPrep(off)
	if len(p.Admin) != 0 || p.Restart || len(p.Skip) != 1 || !strings.Contains(p.Skip[0], "virtualization is off in the firmware") {
		t.Fatalf("firmware off: %+v", p)
	}
	arm := all
	arm.Arch = "arm64"
	if p := planWindowsPrep(arm); !strings.Contains(strings.Join(p.Skip, " "), "x86_64") {
		t.Fatalf("arm64: %+v", p)
	}
}

// A system install's service account finds nothing installed per user:
// Git and QEMU go in for the whole machine, never for one user or Scoop.
func TestWindowsPrepForTheWholeMachine(t *testing.T) {
	p := planWindowsPrep(winPrepState{System: true, Arch: "amd64", Winget: true, Scoop: true,
		WHPX: whpxHost{Known: true, FirmwareVirt: true}, WSL: wslHost{Exe: true}})
	if len(p.User) != 0 {
		t.Errorf("per-user steps on a system install: %s", prepWhats(p.User))
	}
	script := adminScript(p.Admin, `C:\t\r.txt`)
	if !strings.Contains(script, "Git.Git --scope machine") || !strings.Contains(script, "SoftwareFreedomConservancy.QEMU") {
		t.Errorf("admin step:\n%s", script)
	}
}

// winget installs from its own source, quietly: a fresh Windows' broken
// Microsoft Store source makes it refuse to choose one otherwise, and its
// progress bars are mojibake in Windows PowerShell.
func TestWindowsPrepWingetFromItsOwnSource(t *testing.T) {
	p := planWindowsPrep(winPrepState{System: true, Arch: "amd64", Winget: true,
		WHPX: whpxHost{Known: true, FirmwareVirt: true, Platform: true, Hypervisor: true}, WSL: wslHost{Exe: true, Installed: true, VMP: 1, Hypervisor: true, Known: true}})
	script := adminScript(p.Admin, `C:\t\r.txt`)
	if strings.Count(script, "--source winget") != 2 || !strings.Contains(script, "[Console]::OutputEncoding = [Text.Encoding]::UTF8") || !strings.Contains(script, `-notmatch '[\u2580-\u259F]'`) {
		t.Errorf("admin step:\n%s", script)
	}
	for _, st := range p.Admin {
		if !strings.Contains(st.Fix, "--source winget") {
			t.Errorf("%s: fix %q", st.What, st.Fix)
		}
	}
	// winget's licence notice, printed once a package, stays out; what it
	// did stays in.
	if !strings.Contains(script, "-notmatch '"+wingetLicenceLines+"'") {
		t.Errorf("the licence lines aren't filtered:\n%s", script)
	}
	licence := regexp.MustCompile(wingetLicenceLines)
	for line, drop := range map[string]bool{
		"This application is licensed to you by its owner.":                                          true,
		"Microsoft is not responsible for, nor does it grant any licenses to, third-party packages.": true,
		"Found Git [Git.Git] Version 2.56.1":                                                         false,
		"Successfully installed":                                                                     false,
	} {
		if licence.MatchString(line) != drop {
			t.Errorf("%q: dropped %v", line, !drop)
		}
	}
}

// The report separates what failed, with its fix, from what works after
// a restart; a wake setting the hardware refuses is no failure.
func TestWindowsPrepReport(t *testing.T) {
	bare := winPrepState{System: true, Arch: "amd64", Winget: true,
		WHPX:    whpxHost{Known: true, FirmwareVirt: true},
		WSL:     wslHost{Exe: true},
		WakeFix: "powercfg /deviceenablewake \"Ethernet\""}
	p := planWindowsPrep(bare)
	failed := map[string]string{"Git for Windows": "exit -1978335138", "wake-on-LAN settings": "exit 1"}
	lines := strings.Join(prepReport(p, planWindowsPrep(bare), failed), "\n")
	for _, want := range []string{
		"takt: Git for Windows didn't install (exit -1978335138). Install it yourself: in PowerShell as administrator: winget install --id Git.Git -e --scope machine --source winget",
		"takt: no network adapter here can wake this machine, so Takt won't put it to sleep when idle",
		"takt: works after a restart of Windows: the Windows Hypervisor Platform feature, QEMU, WSL 2 and the Virtual Machine Platform feature",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("lacks %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "or failed above") || strings.Count(lines, "Git for Windows") != 1 || strings.Contains(lines, "wake-on-LAN settings failed") {
		t.Errorf("report:\n%s", lines)
	}
}

// Setup said Windows' own lines mid-way (seen: "WARNING: Restart is
// suppressed because NoRestart is specified." and powercfg's "You do not
// have permission to enable or disable device wake."): its report says
// what they mean, so the steps keep them to themselves.
func TestWindowsPrepKeepsWindowsOwnLinesToItself(t *testing.T) {
	p := planWindowsPrep(winPrepState{Arch: "amd64", Git: true,
		WHPX:    whpxHost{Known: true, FirmwareVirt: true, QEMU: `C:\q\qemu-system-x86_64.exe`},
		WSL:     wslHost{Exe: true, Installed: true, VMP: 1, Hypervisor: true, Known: true},
		WakeFix: "powercfg /deviceenablewake \"Intel Ethernet\""})
	script := adminScript(p.Admin, `C:\t\r.txt`)
	if strings.Contains(strings.ReplaceAll(script, "-NoRestart -WarningAction SilentlyContinue", ""), "-NoRestart") {
		t.Errorf("a feature warns that it suppressed the restart:\n%s", script)
	}
	if !strings.Contains(script, `$null = & { $ErrorActionPreference = 'Stop'; powercfg /deviceenablewake "Intel Ethernet" } 2>&1`) {
		t.Errorf("powercfg's own words come through:\n%s", script)
	}
}

// A whole-machine install on a Windows without winget (seen: a fresh
// Windows 11) printed PowerShell's raw "'winget' is not recognized" error,
// then a winget command: it says what a per-user install says instead,
// planned so or found so in the administrator step.
func TestWindowsPrepWithoutWingetSaysTheSameForTheWholeMachine(t *testing.T) {
	want := "takt: left out: QEMU (it runs Windows jobs' VMs): no winget or Scoop here; install QEMU for Windows from https://qemu.weilnetz.de/w64/"
	for _, system := range []bool{false, true} {
		s := winPrepState{System: system, Arch: "amd64", Git: true,
			WHPX: whpxHost{Known: true, FirmwareVirt: true, Platform: true, Hypervisor: true},
			WSL:  wslHost{Exe: true, Installed: true, VMP: 1, Hypervisor: true, Known: true}}
		p := planWindowsPrep(s)
		if len(p.Admin) != 0 {
			t.Errorf("system %v: a winget step without winget: %s", system, prepWhats(p.Admin))
		}
		if lines := strings.Join(prepReport(p, planWindowsPrep(s), nil), "\n"); lines != want {
			t.Errorf("system %v: %q", system, lines)
		}
	}
	// Planned with winget, which the administrator's PowerShell then lacks.
	s := winPrepState{System: true, Arch: "amd64", Winget: true,
		WHPX: whpxHost{Known: true, FirmwareVirt: true, Platform: true, Hypervisor: true},
		WSL:  wslHost{Exe: true, Installed: true, VMP: 1, Hypervisor: true, Known: true}}
	p := planWindowsPrep(s)
	if script := adminScript(p.Admin, `C:\t\r.txt`); !strings.Contains(script, "if (-not (Get-Command winget -ErrorAction SilentlyContinue)) { throw '"+noWinget+"' }") {
		t.Errorf("admin step:\n%s", script)
	}
	after := s
	after.Winget = false
	lines := strings.Join(prepReport(p, planWindowsPrep(after), map[string]string{"QEMU": noWinget, "Git for Windows": noWinget}), "\n")
	if strings.Count(lines, want) != 1 || !strings.Contains(lines, "takt: left out: "+gitWithoutWinget) || strings.Contains(lines, "didn't install") || strings.Contains(lines, "winget install") {
		t.Errorf("report:\n%s", lines)
	}
}

// When WSL's own installer fails (seen: a fresh Windows 11 whose stub
// printed "not installed", then the features went on), setup said WSL
// works after a restart while takt doctor asked for wsl --install: setup
// says both steps now, in its own words, never wsl.exe's raw lines.
func TestWindowsPrepSaysWhatWSLStillNeeds(t *testing.T) {
	bare := winPrepState{System: true, Arch: "amd64",
		WHPX: whpxHost{Known: true, FirmwareVirt: true, Platform: true, Hypervisor: true, QEMU: `C:\Program Files\qemu\qemu-system-x86_64.exe`},
		WSL:  wslHost{Exe: true}}
	p := planWindowsPrep(bare)
	script := adminScript(p.Admin, `C:\t\r.txt`)
	if !strings.Contains(script, "$wsl = @(wsl.exe --install --no-distribution 2>&1") || strings.Contains(script, "Where-Object { $_.Trim() } | Write-Host") {
		t.Errorf("WSL's output is shown raw:\n%s", script)
	}
	if !strings.Contains(script, "-NoRestart -WarningAction SilentlyContinue") || !strings.Contains(script, "throw '"+partlyDone+"'") {
		t.Errorf("the fallback warns of the restart or hides that it was used:\n%s", script)
	}
	// WSL itself comes from winget when its installer fails, so one restart
	// finishes it (seen: a second restart and wsl --update were needed).
	if !strings.Contains(script, "winget install --id Microsoft.WSL -e --source winget") || !strings.Contains(script, "if (-not $got) { throw '"+partlyDone+"' }") {
		t.Errorf("the fallback doesn't install WSL itself:\n%s", script)
	}
	lines := strings.Join(prepReport(p, planWindowsPrep(bare), map[string]string{"WSL 2 and the Virtual Machine Platform feature": partlyDone}), "\n")
	// What is left is said once, in the summary (windowsSteps).
	if !strings.Contains(lines, "takt: "+wslPartly) || strings.Contains(lines, "wsl --") {
		t.Errorf("report:\n%s", lines)
	}
	if strings.Contains(lines, "works after a restart of Windows: WSL") || strings.Contains(lines, partlyDone) {
		t.Errorf("report says WSL just works after a restart:\n%s", lines)
	}
}

// Right after setup asked for a restart, takt status and doctor said to
// run WSL's administrator command: setup notes that it asked, and until
// Windows restarts, what waits for it says so instead.
func TestRestartAskedUntilWindowsRestarts(t *testing.T) {
	dir := t.TempDir()
	boot := time.Now().Add(-time.Hour)
	if restartAskedSince(dir, boot) {
		t.Error("pending with nothing asked")
	}
	recordRestartAsked(dir)
	if !restartAskedSince(dir, boot) {
		t.Error("not pending after setup asked")
	}
	if restartAskedSince(dir, time.Now().Add(time.Minute)) {
		t.Error("still pending after Windows restarted")
	}
	if restartAskedSince(dir, time.Time{}) {
		t.Error("pending with no boot time")
	}
}
