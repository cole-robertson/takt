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
	dir := exe[:strings.LastIndexAny(exe, `\/`)+1]
	dir = strings.TrimRight(dir, `\/`)
	return windowsSystemPrelude(exe) + fmt.Sprintf("Install-TaktSystem -Coordinator -Source %s -Version %s -Person %s",
		psQuote(dir), psQuote(version), psQuote(person))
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
