package install

import (
	"strings"
	"testing"
)

// The lines takt setup prints on Windows register each task for the person
// running them, running the windowless build beside takt.exe, quoted for
// PowerShell whatever the folder is called.
func TestWindowsTaskLines(t *testing.T) {
	dir := `C:\Users\o'brien\AppData\Local\takt\bin`
	coord := WindowsCoordinatorTask(dir)
	for _, want := range []string{
		`-TaskName 'takt-coordinator'`,
		`-Execute 'C:\Users\o''brien\AppData\Local\takt\bin\takt-worker.exe'`,
		`-Argument 'worker supervise coordinator'`,
		`-WorkingDirectory 'C:\Users\o''brien\AppData\Local\takt\bin'`,
		`New-ScheduledTaskTrigger -AtLogOn -User $u`,
		`-RunLevel Limited`,
		`Start-ScheduledTask -TaskName 'takt-coordinator'`,
	} {
		if !strings.Contains(coord, want) {
			t.Errorf("coordinator line lacks %s:\n%s", want, coord)
		}
	}
	if strings.Contains(coord, "\n") {
		t.Error("the line must paste as one line")
	}
	if w := WindowsWorkerTask(dir); !strings.Contains(w, `-TaskName 'takt-worker'`) || !strings.Contains(w, `-Argument 'worker supervise'`) {
		t.Errorf("worker line:\n%s", w)
	}
}
