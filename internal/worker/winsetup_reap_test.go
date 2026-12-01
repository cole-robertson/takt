//go:build !windows

package worker

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// A setup VM building a project's image belongs to the job attempt that
// started it: when that attempt ends (an infra failure, a retry elsewhere,
// a cancel, a worker restart), the reaper destroys it like the job's VM.
// A setup VM named by its image's key (an older build's, or windows-run's)
// goes once no build holds that image's lock: a build whose process ended
// (a worker update) left it running for nobody.
func TestReapWindowsSetupVMs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	const live, ended = "20261201-021552-a3d15616", "20261201-014545-4cc55252"
	const orphanKey, buildingKey = "38cc8404db4e37b7", "2ddefd4256d5a629"
	running := []string{winSetupDomain(live, 1), winSetupDomain(live, 0), winSetupDomain(ended, 0), winSetupPrefix + orphanKey, winSetupPrefix + buildingKey, winSetupPrefix + "0000000000000000"}
	root := t.TempDir()
	jobsDir := filepath.Join(root, "jobs")
	for _, k := range []string{orphanKey, buildingKey} {
		_ = os.MkdirAll(filepath.Join(root, "projects", k, "vm"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "projects", k, "disk-building.qcow2"), []byte("x"), 0o644)
	}
	unlock, err := lockWinProject(context.Background(), filepath.Join(root, "projects", buildingKey), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var destroyed []string
	old := virsh
	virsh = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "list":
			return strings.Join(running, "\n") + "\n", nil
		case "destroy":
			destroyed = append(destroyed, args[1])
		}
		return "", nil
	}
	defer func() { virsh = old }()
	reaped := reapWindowsVMs(func(job string, attempt int) bool { return !(job == live && attempt == 1) }, jobsDir)
	sort.Strings(reaped)
	want := []string{winSetupDomain(ended, 0), winSetupDomain(live, 0), winSetupPrefix + orphanKey}
	sort.Strings(want)
	if !reflect.DeepEqual(reaped, want) {
		t.Fatalf("reaped %v, want %v", reaped, want)
	}
	if fileExists(filepath.Join(root, "projects", orphanKey, "disk-building.qcow2")) || !fileExists(filepath.Join(root, "projects", buildingKey, "disk-building.qcow2")) {
		t.Fatal("the orphan's half-built disk stayed, or a live build's went")
	}
	if job, attempt, ok := winAttemptOfDomain(winSetupDomain(live, 1)); !ok || job != live || attempt != 1 {
		t.Fatalf("%s %d %v", job, attempt, ok)
	}

	// Stopping an attempt destroys its setup VM too.
	destroyed = nil
	StopWindowsVM(ended, 0)
	found := false
	for _, d := range destroyed {
		found = found || d == winSetupDomain(ended, 0)
	}
	if !found {
		t.Fatalf("destroyed %v", destroyed)
	}
}
