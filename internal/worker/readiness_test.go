//go:build !windows

package worker

import (
	"strings"
	"testing"
)

func TestTartPullProgressIsReadFromItsOutput(t *testing.T) {
	out := "pulling ghcr.io/cirruslabs/macos-tahoe-base:latest...\npulling manifest...\npulling disk (27.1 GB compressed)...\n0%\r1%\r2%\r45%"
	p, ok := ParsePullProgress(out)
	if !ok || p.Percent != 45 || p.Size != "27.1 GB" || p.String() != "downloading 45% of 27.1 GB" {
		t.Fatalf("got %+v %v %q", p, ok, p.String())
	}
	if _, ok := ParsePullProgress("pulling manifest...\nwaiting for lock..."); ok {
		t.Fatal("progress read from output without any")
	}
	if p, _ := ParsePullProgress("pulling NVRAM...\n100%"); p.Percent != 100 || p.String() != "downloading 100%" {
		t.Fatalf("got %+v", p)
	}
}

func TestARunningPullIsFoundWhoeverStartedIt(t *testing.T) {
	ps := "ARGS\n/Users/carmine/.local/bin/tart pull ghcr.io/cirruslabs/macos-tahoe-xcode:latest\nsh -c tart pull ghcr.io/cirruslabs/ubuntu:latest && tart pull x\n"
	if !pullInPS(ps, "ghcr.io/cirruslabs/macos-tahoe-xcode:latest") || !pullInPS(ps, "ghcr.io/cirruslabs/ubuntu:latest") {
		t.Fatal("missed a running pull")
	}
	if pullInPS(ps, "ghcr.io/cirruslabs/macos-tahoe-base:latest") {
		t.Fatal("saw a pull that isn't running")
	}
}

func TestDockerProblemsComeWithTheirFix(t *testing.T) {
	cases := []struct {
		out     string
		inGroup bool
		detail  string
		fix     string
	}{
		{"permission denied while trying to connect to the docker API at unix:///var/run/docker.sock", false, "can't use Docker", "usermod -aG docker carmine"},
		{"permission denied while trying to connect to the docker API", true, "session started before", "log out and back in"},
		{"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", false, "not running", "systemctl enable --now docker"},
	}
	for _, c := range cases {
		item, ok := DockerProblem(c.out, c.inGroup, "carmine")
		if !ok || !item.Blocking || !strings.Contains(item.Detail, c.detail) || !strings.Contains(item.Fix, c.fix) {
			t.Errorf("%q: %+v", c.out, item)
		}
	}
}
