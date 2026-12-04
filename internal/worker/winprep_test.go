package worker

import (
	"strings"
	"testing"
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
