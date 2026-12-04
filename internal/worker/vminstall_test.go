//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Three jobs that start together install takt in the Linux VM once: each
// under one lock, from the build the Mac staged in the cache it shares,
// and the binary is renamed into place (they once all failed writing one
// /tmp/takt.new).
func TestLinuxVMInstallsTaktOnceWhenJobsStartTogether(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "bin")
	_ = os.MkdirAll(fake, 0o755)
	// sudo runs its command as is, and counts the installs.
	_ = os.WriteFile(filepath.Join(fake, "sudo"), []byte("#!/bin/sh\n[ \"$1\" = install ] && echo x >>"+filepath.Join(dir, "installs")+"\nexec \"$@\"\n"), 0o755)
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock here")
	}
	src := filepath.Join(dir, "staged", "takt-linux-amd64")
	_ = os.MkdirAll(filepath.Dir(src), 0o755)
	_ = os.WriteFile(src, []byte("build\n"), 0o755)
	bin, version := filepath.Join(dir, "takt"), filepath.Join(dir, "takt.version")
	script := vmInstallScript(src, "1.2.3", version, bin)
	if strings.Contains(script, "curl") {
		t.Fatalf("the VM reaches the network for takt:\n%s", script)
	}
	var wg sync.WaitGroup
	errs := make(chan string, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command("/bin/sh", "-s")
			cmd.Stdin = strings.NewReader(script)
			cmd.Env = append(os.Environ(), "PATH="+fake+":"+os.Getenv("PATH"))
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- err.Error() + ": " + string(out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if b, _ := os.ReadFile(bin); string(b) != "build\n" {
		t.Fatalf("takt: %q", b)
	}
	if b, _ := os.ReadFile(version); strings.TrimSpace(string(b)) != "1.2.3" {
		t.Fatalf("version: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "installs")); strings.Count(string(b), "x") != 1 {
		t.Fatalf("installed %d times", strings.Count(string(b), "x"))
	}
}
