package install

import (
	_ "embed"
	"fmt"
	"strings"
)

// WindowsSystemScript is the PowerShell that installs Takt for the whole
// Windows machine (Install-TaktSystem) and removes it (Uninstall-TaktSystem):
// Windows services that start at boot as Takt's own account. takt system
// script prints it, and the coordinator's join installer runs it; takt.exe
// itself registers no service and writes no script (see windows.go).
//
//go:embed windows_system.ps1
var WindowsSystemScript string

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// windowsSystemPrelude loads the script from takt.exe exe into PowerShell.
func windowsSystemPrelude(exe string) string {
	return "(& " + psQuote(exe) + " system script) -join [Environment]::NewLine | Invoke-Expression; "
}

// WindowsSystemSetupLine is what takt setup prints for a PowerShell run as
// administrator: the coordinator and this machine's worker as services,
// from takt.exe exe (and takt-worker.exe beside it), for person.
func WindowsSystemSetupLine(exe, version, person string) string {
	return windowsSystemLine(exe, version, person, "-Coordinator ")
}

// WindowsSystemWorkerLine moves a joined worker's per-user install to the
// whole machine: its worker only, never a coordinator (-WorkerOnly).
func WindowsSystemWorkerLine(exe, version, person string) string {
	return windowsSystemLine(exe, version, person, "-WorkerOnly ")
}

func windowsSystemLine(exe, version, person, role string) string {
	dir := strings.TrimRight(exe[:strings.LastIndexAny(exe, `\/`)+1], `\/`)
	// A versioned build (versions\takt-<v>.exe) installs from the folder
	// above it, where takt-worker.exe is.
	if i := strings.LastIndexAny(dir, `\/`); i >= 0 && strings.EqualFold(dir[i+1:], "versions") {
		dir = dir[:i]
	}
	return windowsSystemPrelude(exe) + fmt.Sprintf("Install-TaktSystem %s-Source %s -Version %s -Person %s",
		role, psQuote(dir), psQuote(version), psQuote(person))
}

// WindowsSystemJoinLine installs Takt for the whole machine as a worker
// that joins with joinArgs (takt worker join's arguments).
func WindowsSystemJoinLine(exe, version, person string, joinArgs []string) string {
	dir := strings.TrimRight(exe[:strings.LastIndexAny(exe, `\/`)+1], `\/`)
	q := make([]string, len(joinArgs))
	for i, a := range joinArgs {
		q[i] = psQuote(a)
	}
	return windowsSystemPrelude(exe) + fmt.Sprintf("Install-TaktSystem -Source %s -Version %s -Person %s -JoinArgs @(%s)",
		psQuote(dir), psQuote(version), psQuote(person), strings.Join(q, ","))
}

// WindowsElevated is PowerShell that runs cmd as an administrator: at
// once when this PowerShell is one, else through one User Account Control
// prompt, showing what it printed and failing when it failed.
func WindowsElevated(cmd string) string {
	full := "$code = 0; try { " + cmd + " } catch { Write-Host $_.Exception.Message; $code = 1 }; exit $code"
	return `$takt_admin = (New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)` + "\r\n" +
		`if ($takt_admin) { ` + cmd + ` } else {` + "\r\n" +
		`  Write-Host 'takt: Windows asks you once to let Takt install for the whole machine (User Account Control)'` + "\r\n" +
		`  $takt_log = Join-Path ([IO.Path]::GetTempPath()) ('takt-system-' + [Guid]::NewGuid().ToString('N') + '.log')` + "\r\n" +
		`  $takt_full = "Start-Transcript -Path '$takt_log' | Out-Null; " + ` + psQuote(full) + ` + "; Stop-Transcript | Out-Null"` + "\r\n" +
		`  $takt_enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($takt_full))` + "\r\n" +
		`  try { $takt_p = Start-Process powershell.exe -Verb RunAs -Wait -PassThru -WindowStyle Hidden -ArgumentList '-NoProfile', '-ExecutionPolicy', 'Bypass', '-EncodedCommand', $takt_enc }` + "\r\n" +
		`  catch { throw "takt: installing for the whole machine needs an administrator once, and Windows didn't get one ($($_.Exception.Message)); run the installer with TAKT_USER=1 to install for yourself alone" }` + "\r\n" +
		`  if (Test-Path $takt_log) { Get-Content $takt_log | Where-Object { $_ -notmatch '^\*+$|^(Windows PowerShell transcript|Start time|End time|Username|RunAs User|Configuration Name|Machine|Host Application|Process ID|PS|CLRVersion|BuildVersion|WSManStackVersion|SerializationVersion|Transcript started)' } | Write-Host; Remove-Item -Force $takt_log }` + "\r\n" +
		`  if ($takt_p.ExitCode -ne 0) { throw "takt: the administrator step failed (exit $($takt_p.ExitCode))" }` + "\r\n" +
		`}` + "\r\n"
}

// WindowsSystemUninstallLine removes a system install, and the files
// alsoRemove names (the agent skills takt setup installed).
func WindowsSystemUninstallLine(exe string, alsoRemove []string) string {
	line := windowsSystemPrelude(exe) + "Uninstall-TaktSystem"
	if len(alsoRemove) > 0 {
		q := make([]string, len(alsoRemove))
		for i, p := range alsoRemove {
			q[i] = psQuote(p)
		}
		line += " -AlsoRemove " + strings.Join(q, ", ")
	}
	return line
}
