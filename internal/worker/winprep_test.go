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
