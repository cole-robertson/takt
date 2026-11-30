//go:build !windows

package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestProvisionScriptMountsTheCacheAtTheMacsPath(t *testing.T) {
	s := provisionScript("/Users/dev/Library/Caches/takt", "192.168.50.136 workstation.local # takt", "0.1.0+x")
	for _, want := range []string{
		"mount -t virtiofs com.apple.virtio-fs.automount /mnt/takt-share",
		"sudo mkdir -p '/Users/dev/Library/Caches'",
		"sudo ln -sfn '/mnt/takt-share/takt' '/Users/dev/Library/Caches/takt'",
		"'192.168.50.136 workstation.local # takt'",
		"docker.io",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestMarkerFilterKeepsTheResultLineOutOfTheLog(t *testing.T) {
	var log bytes.Buffer
	f := &markerFilter{w: &log}
	_, _ = f.Write([]byte("warning: slow\n"))
	_, _ = f.Write([]byte("\n__TAKT_RESULT__{\"exit_code\":0}\n"))
	if log.String() != "warning: slow\n\n" {
		t.Fatalf("log %q", log.String())
	}
}

func TestAMarkerOfAJobThatIsGoneDoesNotKeepTheVMUp(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "old")
	_ = os.WriteFile(stale, nil, 0o644) // written before markers named a process
	if markerAlive(stale) {
		t.Fatal("an empty marker kept the VM up")
	}
	gone := filepath.Join(dir, "gone")
	_ = os.WriteFile(gone, []byte("999999999"), 0o644)
	if markerAlive(gone) {
		t.Fatal("a marker of a dead process kept the VM up")
	}
	live := filepath.Join(dir, "live")
	_ = os.WriteFile(live, []byte(strconv.Itoa(os.Getpid())), 0o644)
	if !markerAlive(live) {
		t.Fatal("a running job's marker was ignored")
	}
}
