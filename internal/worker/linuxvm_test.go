//go:build !windows

package worker

import (
	"bytes"
	"strings"
	"testing"
)

func TestProvisionScriptMountsTheCacheAtTheMacsPath(t *testing.T) {
	s := provisionScript("/Users/carmine/Library/Caches/takt", "192.168.8.136 chalk.local # takt", "0.1.0+x")
	for _, want := range []string{
		"mount -t virtiofs com.apple.virtio-fs.automount /mnt/takt-share",
		"sudo mkdir -p '/Users/carmine/Library/Caches'",
		"sudo ln -sfn '/mnt/takt-share/takt' '/Users/carmine/Library/Caches/takt'",
		"'192.168.8.136 chalk.local # takt'",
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
