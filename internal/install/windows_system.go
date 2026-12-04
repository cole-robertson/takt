package install

import (
	_ "embed"
	"fmt"
	"strings"
	"time"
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

// WindowsConsentWait is how long WindowsElevated waits for someone to
// approve Windows' administrator prompt before it gives up.
const WindowsConsentWait = 5 * time.Minute

// WindowsElevated is PowerShell that runs cmd as an administrator: at
// once when this PowerShell is one, else through one User Account Control
// prompt, showing what it printed and failing when it failed. what says
// what the administrator is for ("install Takt for the whole machine");
// retry says how to try again.
//
// Windows shows a prompt asked for from a window that isn't in front as a
// flashing shield on the taskbar, so it says so while it waits, and gives
// up after WindowsConsentWait. Asking blocks until someone answers, so the
// request runs on a thread of its own, and the elevated PowerShell first
// claims a ticket file this one made: once this one gives up and takes the
// ticket back, a prompt approved later runs nothing, so a timeout never
// leaves the machine half set up. The elevated window isn't hidden.
func WindowsElevated(cmd, what, retry string) string {
	return windowsElevated(cmd, what, retry, int(WindowsConsentWait/time.Second))
}

// WindowsElevatedVar is WindowsElevated for a command a PowerShell variable
// holds when it runs (varName without its $, such as cmd): what the join
// line builds from its own download folder and arguments.
func WindowsElevatedVar(varName, what, retry string) string {
	return windowsElevatedVar(varName, what, retry, int(WindowsConsentWait/time.Second))
}

func windowsElevatedVar(varName, what, retry string, waitSecs int) string {
	v := "$" + varName
	full := "('$code = 0; try { ' + " + v + " + ' } catch { Write-Host $_.Exception.Message; $code = 1 }; Stop-Transcript | Out-Null; exit $code')"
	return elevatedScript("Invoke-Expression "+v, full, what, retry, waitSecs)
}

func windowsElevated(cmd, what, retry string, waitSecs int) string {
	full := "$code = 0; try { " + cmd + " } catch { Write-Host $_.Exception.Message; $code = 1 }; Stop-Transcript | Out-Null; exit $code"
	return elevatedScript(cmd, psQuote(full), what, retry, waitSecs)
}

// elevatedScript fills windowsElevatedPS: cmd runs here when this
// PowerShell is an administrator; full is a PowerShell expression for what
// the elevated PowerShell runs.
func elevatedScript(cmd, full, what, retry string, waitSecs int) string {
	within := fmt.Sprintf("%d minutes", waitSecs/60)
	if waitSecs < 120 {
		within = fmt.Sprintf("%d seconds", waitSecs)
	}
	nothing := "Nothing was changed on this machine. " + retry
	s := strings.NewReplacer(
		"@CMD@", cmd,
		"@FULL@", full,
		"@ASK@", psQuote("takt: Windows asks once for an administrator, to "+what+" (User Account Control)."),
		"@WAIT@", fmt.Sprint(waitSecs),
		"@TIMEOUT@", psQuote("takt: nobody approved the administrator prompt within "+within+", so Takt stopped waiting. "+nothing+" If the prompt is still open, answering it now changes nothing."),
		"@NOTHING@", psQuote(nothing),
		"@RETRY@", psQuote(retry),
	).Replace(windowsElevatedPS)
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// windowsElevatedPS is WindowsElevated's PowerShell, its @NAMES@ filled in.
const windowsElevatedPS = `$takt_admin = (New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if ($takt_admin) { @CMD@ } else {
  Write-Host @ASK@
  Write-Host 'takt: Approve the administrator prompt (it may be behind this window: look for a flashing shield on the taskbar).'
  $takt_q = { "'" + ($args[0] -replace "'", "''") + "'" }
  $takt_id = [Guid]::NewGuid().ToString('N')
  $takt_log = Join-Path ([IO.Path]::GetTempPath()) ('takt-system-' + $takt_id + '.log')
  $takt_go = Join-Path ([IO.Path]::GetTempPath()) ('takt-system-' + $takt_id + '.ticket')
  [IO.File]::WriteAllText($takt_go, '')
  $takt_full = "try { [IO.File]::Move($(& $takt_q $takt_go), $(& $takt_q ($takt_go + '.taken'))) } catch { exit 3 }; Remove-Item -Force -LiteralPath $(& $takt_q ($takt_go + '.taken')); Start-Transcript -Path $(& $takt_q $takt_log) | Out-Null; " + @FULL@
  $takt_enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($takt_full))
  $takt_rs = [PowerShell]::Create()
  [void]$takt_rs.AddScript('param($a) Start-Process powershell.exe -Verb RunAs -PassThru -ErrorAction Stop -ArgumentList $a').AddArgument(@('-NoProfile', '-ExecutionPolicy', 'Bypass', '-EncodedCommand', $takt_enc))
  $takt_h = $takt_rs.BeginInvoke()
  $takt_deadline = (Get-Date).AddSeconds(@WAIT@)
  while (-not $takt_h.IsCompleted -and (Get-Date) -lt $takt_deadline) { Start-Sleep -Milliseconds 250 }
  if (-not $takt_h.IsCompleted) {
    $takt_back = $false
    try { [IO.File]::Move($takt_go, $takt_go + '.expired'); Remove-Item -Force -LiteralPath ($takt_go + '.expired'); $takt_back = $true } catch { }
    if ($takt_back) { throw @TIMEOUT@ }
    while (-not $takt_h.IsCompleted) { Start-Sleep -Milliseconds 250 }
  }
  $takt_p = $null
  try { $takt_p = @($takt_rs.EndInvoke($takt_h))[0] } catch { $takt_err = $_.Exception; if ($takt_err.InnerException) { $takt_err = $takt_err.InnerException } }
  if (-not $takt_p) {
    Remove-Item -Force -LiteralPath $takt_go -ErrorAction SilentlyContinue
    throw ("takt: Windows didn't get an administrator (" + $takt_err.Message + "). " + @NOTHING@)
  }
  $takt_p.WaitForExit()
  if (Test-Path $takt_log) { Get-Content $takt_log | Where-Object { $_ -notmatch '^\*+$|^>> TerminatingError\(|^(Windows PowerShell transcript|Start time|End time|Username|RunAs User|Configuration Name|Machine|Host Application|Process ID|PS|CLRVersion|BuildVersion|WSManStackVersion|SerializationVersion|Transcript started|Transcript ended)' } | Write-Host; Remove-Item -Force $takt_log }
  if ($takt_p.ExitCode -ne 0) { throw ("takt: the administrator step failed (exit " + $takt_p.ExitCode + "). " + @RETRY@) }
}
`

// WindowsSystemUninstallLine removes a system install, and the files
// alsoRemove names (the agent skills takt setup installed).
func WindowsSystemUninstallLine(exe string, alsoRemove []string) string {
	return windowsSystemPrelude(exe) + uninstallCall(alsoRemove)
}

func uninstallCall(alsoRemove []string) string {
	line := "Uninstall-TaktSystem"
	if len(alsoRemove) > 0 {
		q := make([]string, len(alsoRemove))
		for i, p := range alsoRemove {
			q[i] = psQuote(p)
		}
		line += " -AlsoRemove " + strings.Join(q, ", ")
	}
	return line
}

// WindowsSystemUninstallScript is the PowerShell takt uninstall runs, as
// an administrator, to remove a system install itself: the script, then
// Uninstall-TaktSystem, sparing the takt.exe with process id spare that
// waits for it, which it moves to spareTo when it is one of the install's
// own (that folder goes). keepAccount keeps Takt's account.
func WindowsSystemUninstallScript(alsoRemove []string, keepAccount bool, spare int, spareTo string) string {
	call := uninstallCall(alsoRemove)
	if keepAccount {
		call += " -KeepAccount"
	}
	call += fmt.Sprintf(" -Spare %d -SpareTo %s", spare, psQuote(spareTo))
	return WindowsSystemScript + "\r\n" + call + "\r\n"
}
