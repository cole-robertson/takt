package install

import (
	"strings"
	"testing"
)

func TestWindowsSystemLines(t *testing.T) {
	setup := WindowsSystemSetupLine(`C:\Users\o'neil\AppData\Local\takt\bin\takt.exe`, "1.2.3", `PC\o'neil`)
	for _, want := range []string{
		`(& 'C:\Users\o''neil\AppData\Local\takt\bin\takt.exe' system script) -join [Environment]::NewLine | Invoke-Expression; `,
		`Install-TaktSystem -Coordinator -Source 'C:\Users\o''neil\AppData\Local\takt\bin' -Version '1.2.3' -Person 'PC\o''neil'`,
	} {
		if !strings.Contains(setup, want) {
			t.Errorf("setup line lacks %q:\n%s", want, setup)
		}
	}
	un := WindowsSystemUninstallLine(`C:\ProgramData\takt\bin\takt.exe`, []string{`C:\Users\a\.claude\skills\takt`})
	if !strings.HasSuffix(un, `Uninstall-TaktSystem -AlsoRemove 'C:\Users\a\.claude\skills\takt'`) {
		t.Errorf("uninstall line: %s", un)
	}
}

// The elevated step's transcript records an error a step caught and
// worded itself (seen: ">> TerminatingError(powercfg.exe): ... You do not
// have permission to enable or disable device wake."): it never shows it.
func TestWindowsElevatedHidesCaughtErrorsFromItsTranscript(t *testing.T) {
	if s := WindowsElevated("x", "y", "z"); !strings.Contains(s, `-notmatch '^\*+$|^>> TerminatingError\(|`) {
		t.Fatalf("transcript filter:\n%s", s)
	}
}

// takt uninstall on a whole-machine Windows install printed a line for an
// administrator's PowerShell, even to one: it runs this itself now. The
// takt.exe that waits for it is spared and moved out of the folder that
// goes, which it couldn't be deleted from while it runs.
func TestWindowsSystemUninstallScript(t *testing.T) {
	s := WindowsSystemUninstallScript([]string{`C:\Users\a\.claude\skills\takt`}, true, 4242, `C:\Users\a\AppData\Local\Temp\takt-uninstalled-4242.exe`)
	if !strings.HasPrefix(s, WindowsSystemScript) {
		t.Fatal("the script doesn't define Uninstall-TaktSystem first")
	}
	if !strings.HasSuffix(s, "\r\nUninstall-TaktSystem -AlsoRemove 'C:\\Users\\a\\.claude\\skills\\takt' -KeepAccount -Spare 4242 -SpareTo 'C:\\Users\\a\\AppData\\Local\\Temp\\takt-uninstalled-4242.exe'\r\n") {
		t.Fatalf("call: %q", s[len(WindowsSystemScript):])
	}
	for _, want := range []string{"[int]$Spare = 0", "-and $_.Id -ne $Spare })", "Move-Item -Force -LiteralPath $sp.Path -Destination $SpareTo"} {
		if !strings.Contains(WindowsSystemScript, want) {
			t.Errorf("Uninstall-TaktSystem lacks %q", want)
		}
	}
}

// Uninstall said "removed takt's WSL distro takt-linux, if it had one (0)":
// it says it removed one only when it did, without WSL's exit code.
func TestWindowsSystemUninstallSaysWhetherItRemovedTheDistro(t *testing.T) {
	s := WindowsSystemScript
	for _, want := range []string{
		"$had = Test-Path (Join-Path $L.Cache 'linux-vm\\wsl\\ext4.vhdx')",
		"if ($p.ExitCode -eq 0) {\n        Write-Host \"takt: removed $($L.Account)'s WSL distro takt-linux (Takt's Linux VM)\"",
		"} elseif ($had) {",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	for _, bad := range []string{"if it had one", "($($p.ExitCode))"} {
		if strings.Contains(s, bad) {
			t.Errorf("the script has %q", bad)
		}
	}
}

// The script is what installs the services: it must name them as the
// worker's service mode does, run them as the account, and never put a
// password anywhere but the service control manager and the account.
func TestWindowsSystemScript(t *testing.T) {
	s := WindowsSystemScript
	for _, want := range []string{
		"function Install-TaktSystem", "function Uninstall-TaktSystem",
		"'takt-worker', 'worker service'", "'takt-coordinator', 'worker service coordinator'",
		"SeServiceLogonRight", "start= auto", "sc.exe failure",
		"`\"users`\": [", "-PasswordNeverExpires", "SpecialAccounts\\UserList",
		"-LocalPort 7743 -Profile Domain, Private -Action Allow", "-LocalPort 5353 -Profile Domain, Private", "    Set-TaktFirewallRule\n    Start-Service -Name 'takt-coordinator'", "Set-TaktFirewallRule -Remove",
		"function Test-TaktWSL", "if ($user -and (Test-TaktWSL))",
		// The network's name quoted: "the network Network Public" read
		// as one name.
		"Windows calls the network `\"$($n.Name)`\" Public",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	for _, bad := range []string{"Set-Content -Path $L.Marker", "Out-File", "Administrators -Member", "S-1-5-32-544 -Member", "Private, Public", "Write-Host $plain", "\u2014"} {
		if strings.Contains(s, bad) {
			t.Errorf("the script has %q", bad)
		}
	}
	// Git for Windows and the rest are installed before either service
	// starts, so the services find git from their first job.
	prep := strings.Index(s, "& $exe worker prepare-windows")
	if prep < 0 || prep > strings.Index(s, "Start-Service -Name 'takt-coordinator'") || prep > strings.Index(s, "Start-Service -Name 'takt-worker'") {
		t.Error("prepare-windows doesn't run before the services start")
	}
	if strings.Count(s, "$plain") > 6 {
		t.Errorf("the password is used in more places than expected: %d", strings.Count(s, "$plain"))
	}
}

// The elevated step brings its prompt up where it can be seen, says where
// to look while it waits, gives up after a while, and then runs nothing,
// even when someone approves the prompt later.
func TestWindowsElevated(t *testing.T) {
	s := WindowsElevated("Install-TaktSystem -Coordinator", "install Takt for the whole machine", "Run the installer again.")
	for _, want := range []string{
		"if ($takt_admin) { Install-TaktSystem -Coordinator } else {",
		"Approve the administrator prompt (it may be behind this window",
		"Start-Process powershell.exe -Verb RunAs -PassThru",
		"$takt_rs.BeginInvoke()",
		"(Get-Date).AddSeconds(300)",
		"nobody approved the administrator prompt within 5 minutes",
		"Nothing was changed on this machine. Run the installer again.",
		"catch { exit 3 }", // the elevated side runs nothing without the ticket
		"'.expired'",       // this side takes it back when it gives up
		"try { Install-TaktSystem -Coordinator } catch",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the elevated step lacks %q:\n%s", want, s)
		}
	}
	for _, bad := range []string{"Hidden", "-Wait", "@CMD@", "@FULL@", "\u2014"} {
		if strings.Contains(s, bad) {
			t.Errorf("the elevated step has %q", bad)
		}
	}
	if strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Error("the elevated step has a bare line feed")
	}
	if short := windowsElevated("x", "y", "z", 20); !strings.Contains(short, "within 20 seconds") {
		t.Errorf("a short wait says it in seconds:\n%s", short)
	}
}

// The join line builds its command at run time: the elevated PowerShell
// gets the variable's value, and an administrator runs it at once.
func TestWindowsElevatedVar(t *testing.T) {
	s := WindowsElevatedVar("cmd", "install Takt", "Run the line again.")
	for _, want := range []string{
		"if ($takt_admin) { Invoke-Expression $cmd } else {",
		`Out-Null; " + ('$code = 0; try { ' + $cmd + ' } catch`,
		"Nothing was changed on this machine. Run the line again.",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("lacks %q:\n%s", want, s)
		}
	}
}
