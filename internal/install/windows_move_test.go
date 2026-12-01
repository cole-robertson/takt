package install

import (
	"strings"
	"testing"
)

// A joined worker moves to the whole machine as a worker only, from the
// build its worker runs (a versioned one installs from the folder above,
// where takt-worker.exe is), and the script keeps its WSL distro's disk.
func TestWindowsSystemWorkerLine(t *testing.T) {
	line := WindowsSystemWorkerLine(`C:\Users\me\AppData\Local\takt\bin\versions\takt-0.1.0+abc.exe`, "0.1.0+abc", `PC\me`)
	for _, want := range []string{
		`(& 'C:\Users\me\AppData\Local\takt\bin\versions\takt-0.1.0+abc.exe' system script)`,
		`Install-TaktSystem -WorkerOnly -Source 'C:\Users\me\AppData\Local\takt\bin' -Version '0.1.0+abc' -Person 'PC\me'`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("worker line lacks %q:\n%s", want, line)
		}
	}
	if strings.Contains(line, "-Coordinator") {
		t.Errorf("a worker's move installs a coordinator:\n%s", line)
	}
	s := WindowsSystemScript
	for _, want := range []string{"[switch]$WorkerOnly", "-not $WorkerOnly", "--import-in-place", "versions\\takt-$v.exe", "/setowner \"*$sid\" /T"} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	if strings.Contains(s, "wsl.exe --unregister takt-linux } | Out-Null\n        Write-Host \"takt: removed $Person's") {
		t.Error("the move still unregisters (deletes) the person's distro")
	}
}
