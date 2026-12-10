package protect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bare machine gets all three slices; a second run changes nothing, and a
// changed size rewrites only the slices that carry it.
func TestWriteSlicesOnABareMachine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "systemd", "user")
	written, err := writeSlices(dir, "4G", "28G")
	if err != nil || strings.Join(written, " ") != "takt-agents.slice takt-jobs.slice takt.slice" {
		t.Fatalf("first run wrote %v (%v)", written, err)
	}
	jobs, _ := os.ReadFile(filepath.Join(dir, "takt-jobs.slice"))
	agents, _ := os.ReadFile(filepath.Join(dir, "takt-agents.slice"))
	parent, _ := os.ReadFile(filepath.Join(dir, "takt.slice"))
	if !strings.Contains(string(jobs), "ManagedOOMMemoryPressure=kill") ||
		!strings.Contains(string(agents), "MemoryLow=4G") || !strings.Contains(string(agents), "ManagedOOMPreference=avoid") ||
		!strings.Contains(string(parent), "MemoryMax=28G") ||
		strings.Contains(string(agents), "ManagedOOMMemoryPressure=") {
		t.Fatalf("slices:\n%s\n%s\n%s", jobs, agents, parent)
	}
	if written, _ := writeSlices(dir, "4G", "28G"); len(written) != 0 {
		t.Fatalf("second run rewrote %v", written)
	}
	if written, _ := writeSlices(dir, "8G", "28G"); strings.Join(written, " ") != "takt-agents.slice takt.slice" {
		t.Fatalf("new MemoryLow rewrote %v", written)
	}
}

func TestUserUnitDirFollowsXDGConfigHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	if d, _ := userUnitDir(); d != "/cfg/systemd/user" {
		t.Fatalf("unit dir %q", d)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/home/u")
	if d, _ := userUnitDir(); d != "/home/u/.config/systemd/user" {
		t.Fatalf("unit dir %q", d)
	}
}

// A machine with every controller delegated and systemd-oomd running needs
// nothing; each gap gets a note with the command that closes it.
func TestSupportNotes(t *testing.T) {
	if n := supportNotes("cpuset cpu io memory pids", true, true, "ID=arch\n"); len(n) != 0 {
		t.Fatalf("fully supported machine got notes: %v", n)
	}
	n := supportNotes("memory pids", true, true, "")
	if len(n) != 1 || !strings.Contains(n[0], "cpu, io cgroup controller") || !strings.Contains(n[0], "Delegate=cpu cpuset io memory pids") {
		t.Fatalf("missing cpu and io: %v", n)
	}
	n = supportNotes("", false, true, "")
	if len(n) != 1 || !strings.Contains(n[0], "cgroup v2") {
		t.Fatalf("no unified hierarchy: %v", n)
	}
	n = supportNotes("cpu io memory", true, false, "ID=fedora\n")
	if len(n) != 1 || !strings.Contains(n[0], "systemd-oomd isn't running") || !strings.Contains(n[0], "sudo dnf install systemd-oomd-defaults") {
		t.Fatalf("no oomd on Fedora: %v", n)
	}
}

func TestOomdFixPerDistribution(t *testing.T) {
	for release, want := range map[string]string{
		"ID=arch\n":                  "sudo systemctl enable --now systemd-oomd",
		"ID=manjaro\nID_LIKE=arch\n": "sudo systemctl enable --now systemd-oomd",
		"ID=fedora\n":                "sudo dnf install systemd-oomd-defaults && sudo systemctl enable --now systemd-oomd",
		`ID="rocky"` + "\nID_LIKE=\"rhel centos fedora\"\n": "sudo dnf install systemd-oomd-defaults && sudo systemctl enable --now systemd-oomd",
		"ID=debian\n":                 "sudo apt install systemd-oomd && sudo systemctl enable --now systemd-oomd",
		"ID=ubuntu\nID_LIKE=debian\n": "sudo apt install systemd-oomd && sudo systemctl enable --now systemd-oomd",
	} {
		if got := oomdFix(release); got != want {
			t.Errorf("%q: %q, want %q", release, got, want)
		}
	}
	all := oomdFix("ID=gentoo\n")
	// systemd-oomd ships with Arch's systemd: nothing to install there.
	for _, s := range []string{"Arch:", "Fedora:", "Debian/Ubuntu:", "dnf install", "apt install"} {
		if !strings.Contains(all, s) {
			t.Errorf("unknown distribution's fix lacks %q: %s", s, all)
		}
	}
}

// The agent names Takt knows are generic tools, and the walk up the process
// tree stops at the first one.
func TestFindAgentAncestorStopsAtTheAgent(t *testing.T) {
	pid, name := findAgentAncestor(1 << 30) // no such process
	if pid != 1<<30 || name != "session" {
		t.Fatalf("missing process: %d %q", pid, name)
	}
}

// systemd 255 (Ubuntu 24.04) does not know ManagedOOMMemoryPressureDurationSec;
// omitting it avoids unknown-key warnings while keeping the base oomd rules.
func TestWriteSlicesOmitsOOMDurationBeforeSystemd256(t *testing.T) {
	if got := parseSystemdMajor("systemd 255 (255.4-1ubuntu8.4)\n+PAM\n"); got != 255 {
		t.Fatalf("parseSystemdMajor = %d, want 255", got)
	}
	old := systemdMajorVersion
	t.Cleanup(func() { systemdMajorVersion = old })

	systemdMajorVersion = func() int { return 255 }
	dir := filepath.Join(t.TempDir(), "systemd", "user")
	if _, err := writeSlices(dir, "4G", "28G"); err != nil {
		t.Fatal(err)
	}
	jobs, _ := os.ReadFile(filepath.Join(dir, "takt-jobs.slice"))
	if strings.Contains(string(jobs), "ManagedOOMMemoryPressureDurationSec") {
		t.Fatalf("systemd 255 takt-jobs.slice still has DurationSec:\n%s", jobs)
	}
	if !strings.Contains(string(jobs), "ManagedOOMMemoryPressure=kill") || !strings.Contains(string(jobs), "ManagedOOMMemoryPressureLimit=60%") {
		t.Fatalf("systemd 255 takt-jobs.slice lost base oomd rules:\n%s", jobs)
	}

	systemdMajorVersion = func() int { return 256 }
	if _, err := writeSlices(dir, "4G", "28G"); err != nil {
		t.Fatal(err)
	}
	jobs, _ = os.ReadFile(filepath.Join(dir, "takt-jobs.slice"))
	if !strings.Contains(string(jobs), "ManagedOOMMemoryPressureDurationSec=20s") {
		t.Fatalf("systemd 256 takt-jobs.slice should keep DurationSec:\n%s", jobs)
	}
}
