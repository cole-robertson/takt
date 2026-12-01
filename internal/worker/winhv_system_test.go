package worker

import (
	"path/filepath"
	"strings"
	"testing"
)

// On a system install only a machine-wide QEMU counts: one in a person's
// profile is out of the service account's reach, and the administrator
// running the installer must not find their own Scoop QEMU and install
// none for the service.
func TestQEMUCandidatesOnASystemInstall(t *testing.T) {
	env := map[string]string{"ProgramFiles": "/pf", "LOCALAPPDATA": "/u/me/AppData/Local", "USERPROFILE": "/u/me", "SCOOP": "/u/me/scoop"}
	get := func(k string) string { return env[k] }
	perUser := strings.Join(qemuCandidatesFor(get, false), " ")
	system := strings.Join(qemuCandidatesFor(get, true), " ")
	if !strings.Contains(perUser, "/u/me/scoop") {
		t.Fatalf("per user: %s", perUser)
	}
	if strings.Contains(system, "/u/me") || !strings.Contains(system, filepath.Join("/pf", "qemu")) {
		t.Fatalf("system: %s", system)
	}
	if !inAProfile("/Users/me/scoop/shims/qemu-system-x86_64.exe", "/Users") || inAProfile("/pf/qemu/qemu-system-x86_64.exe", "/Users") {
		t.Fatal("inAProfile")
	}
}
