package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Uninstall itself stops this user's real services, so only its parts are
// tested here; the first-run trials (script/trials) run it for real, in
// throwaway containers and VMs.

func TestUninstallRemovesOnlyWhatIsInTheHome(t *testing.T) {
	for p, want := range map[string]bool{
		"/home/u/.local/bin/takt": true,
		"/home/u":                 false,
		"/usr/bin/takt":           false,
		"/home/user2/takt":        false,
	} {
		if got := inside("/home/u", p); got != want {
			t.Errorf("inside(/home/u, %s) = %v", p, got)
		}
	}
}

// A directory someone pointed TAKT_CACHE_DIR at stays unless its name says
// it is Takt's: it may be a whole disk.
func TestUninstallLeavesADiskTaktWasPointedAt(t *testing.T) {
	t.Setenv("TAKT_CACHE_DIR", "/mnt/bigdisk")
	t.Setenv("TAKT_STATE_DIR", filepath.Join(t.TempDir(), "takt-state"))
	var notes []string
	dirs := ownDirs(t.TempDir(), &notes)
	for _, d := range dirs {
		if d == "/mnt/bigdisk" {
			t.Fatalf("would remove %s", d)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "/mnt/bigdisk stays") {
		t.Fatalf("notes %q", notes)
	}
	if !strings.Contains(strings.Join(dirs, " "), "takt-state") {
		t.Fatalf("Takt's own state dir isn't removed: %q", dirs)
	}
}

func TestRemoveTreeRemovesReadOnlyDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	ro := filepath.Join(dir, "mod", "pkg@v1")
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ro, "x.go"), nil, 0o444)
	_ = os.Chmod(ro, 0o555)
	if err := removeTree(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
}

// The Windows line stops and removes both Scheduled Tasks, Takt's folders
// and skills, and its folder on the PATH, quoting paths for PowerShell.
func TestWindowsUninstallLine(t *testing.T) {
	line := WindowsUninstallLine(`C:\Users\o'neil\AppData\Local`, `C:\Users\o'neil\AppData\Roaming`, `C:\Users\o'neil`)
	for _, want := range []string{
		"Unregister-ScheduledTask -TaskName $t -Confirm:$false",
		"'takt-coordinator', 'takt-worker'",
		`$d = 'C:\Users\o''neil\AppData\Local\takt'`,
		`'C:\Users\o''neil\AppData\Roaming\takt'`,
		`'C:\Users\o''neil\.claude\skills\takt'`,
		`$_.TrimEnd('\') -ne "$d\bin"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in\n%s", want, line)
		}
	}
	if strings.Contains(line, "\n") || strings.Contains(line, "—") {
		t.Errorf("not one plain line: %q", line)
	}
}
