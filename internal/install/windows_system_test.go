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

// The script is what installs the services: it must name them as the
// worker's service mode does, run them as the account, and never put a
// password anywhere but the service control manager and the account.
func TestWindowsSystemScript(t *testing.T) {
	s := WindowsSystemScript
	for _, want := range []string{
		"function Install-TaktSystem", "function Uninstall-TaktSystem",
		"'takt-worker', 'worker service'", "'takt-coordinator', 'worker service coordinator'",
		"SeServiceLogonRight", "start= delayed-auto", "sc.exe failure",
		"`\"users`\": [", "-PasswordNeverExpires", "SpecialAccounts\\UserList",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	for _, bad := range []string{"Set-Content -Path $L.Marker", "Out-File", "Administrators -Member", "S-1-5-32-544 -Member", "Write-Host $plain", "\u2014"} {
		if strings.Contains(s, bad) {
			t.Errorf("the script has %q", bad)
		}
	}
	if strings.Count(s, "$plain") > 6 {
		t.Errorf("the password is used in more places than expected: %d", strings.Count(s, "$plain"))
	}
}
