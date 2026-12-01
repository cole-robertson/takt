//go:build !windows

package worker

import (
	"bytes"
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A Mac's Linux VM filled its disk to 0 bytes: 35 GB of build cache Takt
// kept as everyone's, base images and volumes it never counted as its own.
// In a VM Takt owns, all of it is Takt's: the build cache goes first, by
// age on every pass and down to what builds used lately under pressure,
// then images and volumes by the same rules, least recently used first.
func TestAVMTaktOwnsTidiesItsWholeDocker(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	day := 24 * time.Hour
	f := &fakeDocker{
		images: []dImage{
			{ID: "sha256:ruby", Tags: []string{"ruby:3.3"}, Created: ago(300 * day), LastTag: ago(2 * day)},
			{ID: "sha256:node", Tags: []string{"node:22"}, Created: ago(200 * day), LastTag: ago(5 * day)},
			{ID: "sha256:dangling", Created: ago(2 * day)},
			{ID: "sha256:busy", Tags: []string{"postgres:16"}, Created: ago(100 * day)},
			{ID: "sha256:pulled-now", Tags: []string{"redis:7"}, Created: ago(100 * day), LastTag: ago(time.Minute)},
		},
		containers: []dContainer{{ID: "c1", State: "running", ImageID: "sha256:busy", Volumes: []string{"pgdata"}}},
		volumes: []dVolume{
			{Name: "pgdata", Created: ago(30 * day)},
			{Name: strings.Repeat("ab", 32), Created: ago(2 * time.Hour)},
			{Name: "notes", Created: ago(20 * day)},
			{Name: "scratch", Created: ago(2 * day)},
		},
	}
	run := func(freeGB uint64) []string {
		f.removed = nil
		d := fakeDisk(freeGB*gb, 100*gb, 0)
		e := &tidyEnv{now: now, root: t.TempDir(), docker: &pruneFreer{fakeDocker: f, d: d}, cacheDisk: d, dockerDisk: d, ownedVM: true}
		runTidy(context.Background(), e.steps(), io.Discard)
		return f.removed
	}

	// With room: the week-old build cache, the untagged image, the
	// anonymous volume and the volume past its age, and nothing else.
	got := run(50)
	want := []string{"build cache 168h0m0s", "image sha256:dangling", "volume notes", "volume " + strings.Repeat("ab", 32)}
	if !slices.Equal(got, want) {
		t.Fatalf("with room: removed %v, want %v", got, want)
	}
	// Short of 15%: the build cache down to the last 3 hours' first, then
	// the oldest pulled images, until back within budget (3 + 3 + 1 GB
	// here, from a pruneFreer that frees 3 GB a prune).
	got = run(9)
	if len(got) < 2 || got[0] != "build cache 168h0m0s" || got[1] != "build cache 3h0m0s" {
		t.Fatalf("short: removed %v", got)
	}
	for _, kept := range []string{"image postgres:16", "image redis:7", "volume pgdata"} {
		if slices.Contains(got, kept) {
			t.Errorf("short: removed %s, which a job uses or was just pulled", kept)
		}
	}

	// On a host, Docker's build cache stays everyone's: only the last resort.
	e := &tidyEnv{now: now, root: t.TempDir(), docker: f}
	for _, st := range e.steps() {
		if st.name == "other images" || st.name == "other volumes" {
			t.Fatalf("a host tidies %s", st.name)
		}
	}
}

// Before a job the VM checks its disk: short, it tidies first; still
// nearly full after that, it refuses the job, saying why, so the job goes
// back to the queue instead of failing halfway through its build.
func TestAVMJobWaitsForRoomOnTheVMsDisk(t *testing.T) {
	oldDisk, oldTidy := vmDockerDisk, vmTidyNow
	defer func() { vmDockerDisk, vmTidyNow = oldDisk, oldTidy }()
	free := 50 * gb
	tidied := 0
	vmDockerDisk = func(context.Context) (uint64, uint64, bool) { return free, 108 * gb, true }
	frees := uint64(0)
	vmTidyNow = func(context.Context, io.Writer) { tidied++; free += frees }

	if why := vmJobDiskRefusal(context.Background(), io.Discard); why != "" || tidied != 0 {
		t.Fatalf("room: %q, tidied %d times", why, tidied)
	}
	free, frees = 3*gb, 20*gb
	var out bytes.Buffer
	if why := vmJobDiskRefusal(context.Background(), &out); why != "" || tidied != 1 || !strings.Contains(out.String(), "tidying its disk first") {
		t.Fatalf("short, tidied back: %q, tidied %d, %q", why, tidied, out.String())
	}
	free, frees = 1*gb, 0
	why := vmJobDiskRefusal(context.Background(), io.Discard)
	if !strings.Contains(why, "only 1.0 GB of 108 GB free") || !strings.Contains(why, "takt status") {
		t.Fatalf("full: %q", why)
	}
}

// Tart grows a stopped VM's disk: by half, in steps of 10 GB, only while
// the Mac keeps 15% free with it.
func TestTheVMDiskGrowsWhenTheMacHasRoom(t *testing.T) {
	if got := grownDiskGB(120); got != 180 {
		t.Fatalf("120 GB grows to %d", got)
	}
	if got := planVMDiskGrowth(120, 400*gb, 1000*gb); got != 180 {
		t.Fatalf("room: %d", got)
	}
	if got := planVMDiskGrowth(120, 200*gb, 1000*gb); got != 120 {
		t.Fatalf("200 GB free less 60 is under 15%% of 1 TB: %d", got)
	}
	// What tart get printed for a Mac's Linux VM.
	tartGet := `{
  "DiskFormat" : "raw",
  "CPU" : 6,
  "State" : "running",
  "Memory" : 8192,
  "Size" : "95.400",
  "OS" : "linux",
  "MACAddress" : "32:8e:55:26:30:63",
  "Disk" : 120,
  "Display" : "1024x768",
  "Running" : true
}`
	if got := parseTartDiskGB(tartGet); got != 120 {
		t.Fatalf("tart get: %d", got)
	}
	if free, size, ok := parseDF("     Avail     1B-blocks\n3221225472 115964116992\n"); !ok || free != 3*gb || size != 108*gb {
		t.Fatalf("df: %d %d %v", free, size, ok)
	}
}

// The host keeps the VM's pass's reading of its disk, its probe reports
// it, and while it is short a note says so with how to give it room, and a
// pass starts at once (not only on the hour).
func TestTheHostReportsTheVMsDiskAndTidiesItOnPressure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TAKT_CACHE_DIR", "")
	t.Setenv("XDG_CACHE_HOME", "")
	oldTidy, oldRead := vmPressureTidy, vmDiskRead
	defer func() { vmPressureTidy, vmDiskRead = oldTidy, oldRead }()
	tidied := make(chan struct{}, 1)
	vmPressureTidy = func(context.Context) { tidied <- struct{}{} }
	vmDiskRead = func(context.Context) (uint64, uint64, error) { return 0, 0, errVMNotRunning }
	vmDiskWatch.Lock()
	vmDiskWatch.lastTidy, vmDiskWatch.lastCheck, vmDiskWatch.busy = time.Time{}, time.Time{}, false
	vmDiskWatch.Unlock()

	rep := readVMTidy("log line\n{\"freed\":{\"build caches\":1073741824},\"disk_free\":3500000000,\"disk_size\":115964116992}\n", nil, io.Discard)
	if rep.Freed[tidyVMBuildCache] != gb {
		t.Fatalf("report %+v", rep)
	}
	disks := vmDisks()
	if len(disks) != 1 || disks[0].FreePercent() != 3 || disks[0].Name != "Linux VM" {
		t.Fatalf("reported %+v", disks)
	}
	select {
	case <-tidied:
	case <-time.After(5 * time.Second):
		t.Fatal("a short VM disk started no pass")
	}
	note, ok := vmDiskNote(disks[0], "tart stop takt-linux; tart set takt-linux --disk-size 170")
	if !ok || note.What != "Linux VM disk" || !note.Info || !strings.Contains(note.Detail, "Linux VM 3% free") || !strings.Contains(note.Fix, "--disk-size") {
		t.Fatalf("note %+v", note)
	}
	if _, ok := vmDiskNote(model.VMDisk{Name: "Linux VM", FreeBytes: 50 * gb, SizeBytes: 108 * gb}, ""); ok {
		t.Fatal("a roomy VM disk has a note")
	}
	_ = os.Remove(vmDiskFile())
}
