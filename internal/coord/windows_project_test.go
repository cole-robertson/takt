package coord

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/registry"
	"takt.now/takt/internal/worker"
)

// A project's Windows image: built where its first job runs, shared when
// another host runs Windows VMs and the registry has room, then pulled.
func TestWindowsProjectImageLease(t *testing.T) {
	c := leaseCoordinator(t)
	now := time.Now()
	ask := func(from, op string, size int64) worker.WinLeaseReply {
		return c.windowsImageLease(from, worker.WinLeaseRequest{Op: op, Arch: "amd64", Format: 2, Key: "0123456789abcdef", Project: "ruby_llm", Size: size}, now)
	}
	// gpubox's peers with Windows VMs on: workstation (laptop is stopped).
	if r := ask("gpubox", "project", 0); r.Action != "build" || !r.Share {
		t.Fatalf("first: %+v", r)
	}
	if r := ask("gpubox", "project-share", 1<<30); !r.Share {
		t.Fatalf("share: %+v", r)
	}
	// It pushed: workstation pulls it.
	tags := filepath.Join(c.registry.Dir, "repos", "takt", "windows-setup", "0123456789abcdef", "_tags")
	if err := os.MkdirAll(tags, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tags, "0123456789abcdef-amd64"), []byte("sha256:x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := ask("workstation", "project", 0); r.Action != "pull" || r.Tag != "0123456789abcdef-amd64" {
		t.Fatalf("pull: %+v", r)
	}

	// The only host with Windows VMs on builds without sharing.
	off := false
	for _, n := range []string{"workstation", "laptop"} {
		m, _, _ := c.store.GetMachine(n)
		m.WindowsVMs = &off
		_ = c.store.UpsertMachine(m)
	}
	r := c.windowsImageLease("gpubox", worker.WinLeaseRequest{Op: "project", Arch: "amd64", Key: "fedcba9876543210", Project: "ruby_llm"}, now)
	if r.Action != "build" || r.Share {
		t.Fatalf("alone: %+v", r)
	}
	// Under the registry's free-space reserve, nothing is shared.
	c.registry = &registry.Server{Dir: t.TempDir(), MinFreeBytes: 1 << 62}
	if r := ask("gpubox", "project-share", 1<<30); r.Share || r.Why == "" {
		t.Fatalf("reserve: %+v", r)
	}
	c.registry = nil
	if r := ask("gpubox", "project", 0); r.Action != "build" || r.Share {
		t.Fatalf("no registry: %+v", r)
	}
}

// The repository names a project's image by its content, never by the
// project (a worktree's folder name would split one image into many).
func TestWinProjectRepo(t *testing.T) {
	if got := worker.WinProjectRepo("0123456789abcdef"); got != "takt/windows-setup/0123456789abcdef" {
		t.Fatalf("%q", got)
	}
	// Asked under another project's name, the same image is there to pull.
	c := leaseCoordinator(t)
	tags := filepath.Join(c.registry.Dir, "repos", "takt", "windows-setup", "0123456789abcdef", "_tags")
	_ = os.MkdirAll(tags, 0o755)
	_ = os.WriteFile(filepath.Join(tags, "0123456789abcdef-amd64"), []byte("sha256:x"), 0o644)
	for _, project := range []string{"spotifast", "spotifast-egui037"} {
		r := c.windowsImageLease("gpubox", worker.WinLeaseRequest{Op: "project", Arch: "amd64", Key: "0123456789abcdef", Project: project}, time.Now())
		if r.Action != "pull" {
			t.Fatalf("%s: %+v", project, r)
		}
	}
}

// What a remote host reports on stderr, and the time a build took, which
// the job's timeout doesn't count.
func TestWinVMStartedAndTheDeadline(t *testing.T) {
	s := parseWinVMStarted("noise\n" + worker.WinVMStartedPrefix + `{"setup_sec":612.5}` + "\ntakt worker windows-vm start: boom\n")
	if s.SetupSec != 612.5 {
		t.Fatalf("%+v", s)
	}
	if got := withoutStartedLine("a\n" + worker.WinVMStartedPrefix + "{}\nb"); got != "a\nb" {
		t.Fatalf("%q", got)
	}
	start := time.Now().Add(-time.Hour)
	j := model.Job{TimeoutSec: 1800, StartedAt: start, SetupSec: 3000}
	if want := start.Add(1800*time.Second + 3000*time.Second); !j.Deadline().Equal(want) {
		t.Fatalf("%v, want %v", j.Deadline(), want)
	}
}
