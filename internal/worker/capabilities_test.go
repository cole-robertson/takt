//go:build !windows

package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The settings the coordinator sends are kept for the probe and the image
// keepers, which run in processes of their own: Windows VMs are off until
// turned on, a Mac's VMs on until turned off, and turning off what a Mac
// runs drops its image from what it downloads.
func TestCapabilitiesAreKeptAndRead(t *testing.T) {
	t.Setenv("TAKT_CACHE_DIR", t.TempDir())
	t.Setenv("TAKT_WINDOWS_VMS", "")
	if windowsVMsOn() || !macOSVMsOn() || !linuxVMOn() {
		t.Fatal("defaults: Windows VMs off, a Mac's VMs on")
	}
	if got := len(macImages()); got != 3 {
		t.Fatalf("a Mac keeps %d images by default", got)
	}
	on, off := true, false
	lines := ApplyCapabilities(Capabilities{WindowsVMs: &on, MacOSVMs: &on, LinuxVM: &off})
	if !windowsVMsOn() || !macOSVMsOn() || linuxVMOn() {
		t.Fatalf("after applying: %+v", readCapabilities())
	}
	if len(lines) == 0 || !strings.Contains(lines[0], "windows_vms=on macos_vms=on linux_vm=off") {
		t.Fatalf("said %q", lines)
	}
	if slices.ContainsFunc(macImages(), func(m macImage) bool { return m.ref == LinuxVMImage }) {
		t.Fatal("the Linux VM's image is still downloaded with the Linux VM off")
	}
	ApplyCapabilities(Capabilities{WindowsVMs: &on, MacOSVMs: &off, LinuxVM: &off})
	if len(macImages()) != 0 || macReadiness() != nil {
		t.Fatal("a Mac with both VMs off still downloads images or needs something")
	}
	// The tests' own switch keeps Windows VMs off whatever the file says.
	t.Setenv("TAKT_WINDOWS_VMS", "off")
	if windowsVMsOn() {
		t.Fatal("TAKT_WINDOWS_VMS=off")
	}
	// The command the coordinator sends over the link.
	if code := runCapabilitiesCLI([]string{"windows_vms=sometimes"}); code != 2 {
		t.Fatalf("a bad value: exit %d", code)
	}
}

// TestHelperHoldBuildLock is the image build another test stops: it holds
// the build lock until it is killed.
func TestHelperHoldBuildLock(t *testing.T) {
	dir := os.Getenv("TAKT_TEST_HOLD_BUILD_LOCK")
	if dir == "" {
		t.Skip("a helper process for TestWindowsVMsOffDeletesTheImage")
	}
	if _, err := lockImageDir(dir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

// Turning Windows VMs off stops the image build (its process, by the PID in
// the lock, and its VM) and deletes the image, its downloads and its state,
// but leaves a running job's VM its directory until the job ends.
func TestWindowsVMsOffDeletesTheImage(t *testing.T) {
	dir := t.TempDir()
	stamp := "20261130-120000"
	for _, p := range []string{"images/" + stamp + "/disk.qcow2", "images/old/disk.qcow2", "downloads/Win11_25H2_English_x64.iso.part", "downloads/virtio-win.iso", "build.json", "keeper.json", "jobs/takt-winvm-ab12-r0/overlay.qcow2"} {
		_ = os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(filepath.Join("images", stamp), filepath.Join(dir, "current"))

	build := exec.Command(os.Args[0], "-test.run=^TestHelperHoldBuildLock$")
	build.Env = append(os.Environ(), "TAKT_TEST_HOLD_BUILD_LOCK="+dir)
	if err := build.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = build.Process.Kill(); _ = build.Wait() })
	exited := make(chan struct{})
	go func() { _ = build.Wait(); close(exited) }()
	for i := 0; i < 400 && !winBuildRunning(dir); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !winBuildRunning(dir) {
		t.Fatal("the helper never took the lock")
	}

	var destroyed []string
	old := virsh
	virsh = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "list":
			// The build's VM, a job's VM, and another Takt's build.
			return "takt-winbuild-" + stamp + "\ntakt-winvm-ab12-r0\ntakt-winbuild-20250101-000000\n", nil
		case "destroy":
			destroyed = append(destroyed, args[1])
		}
		return "", nil
	}
	defer func() { virsh = old }()

	lines := removeWindowsImageIn(dir)
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the build process is still running")
	}
	if winBuildRunning(dir) {
		t.Fatal("the build lock is still held")
	}
	if lookTool("virsh") && !slices.Equal(destroyed, []string{"takt-winbuild-" + stamp}) {
		t.Fatalf("destroyed %v: only this directory's build VM", destroyed)
	}
	left, _ := os.ReadDir(dir)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	if lookTool("virsh") && !slices.Equal(names, []string{"jobs"}) {
		t.Fatalf("left %v, want only the running job's directory", names)
	}
	if !lookTool("virsh") && len(names) != 0 {
		t.Fatalf("left %v without libvirt", names)
	}
	if got := strings.Join(lines, "\n"); !strings.Contains(got, "stopped the Windows image build") || !strings.Contains(got, "deleted the Windows image") {
		t.Fatalf("said %q", got)
	}
	// Again: nothing left to do, nothing said.
	_ = os.RemoveAll(filepath.Join(dir, "jobs"))
	if lines := removeWindowsImageIn(dir); len(lines) != 0 {
		t.Fatalf("a second time said %q", lines)
	}
}
