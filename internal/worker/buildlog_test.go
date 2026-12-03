//go:build !windows

package worker

import (
	"strings"
	"testing"
)

func TestBuildLogSummarizesBuildKitSteps(t *testing.T) {
	cached := `#0 building with "default" instance using docker driver

#1 [internal] load build definition from Dockerfile
#1 transferring dockerfile: 512B done
#1 DONE 0.0s

#2 [internal] load metadata for docker.io/library/ruby:3.4
#2 DONE 0.4s

#5 [1/3] FROM docker.io/library/ruby:3.4@sha256:abc
#5 DONE 0.0s

#6 [2/3] RUN apt-get update
#6 CACHED

#7 [3/3] COPY Gemfile .
#7 CACHED

#8 exporting to image
#8 exporting manifest sha256:def done
#8 DONE 0.1s
`
	for _, tc := range []struct{ log, want string }{
		{cached, "built 1 of 3 steps, 2 cached"},
		{strings.Replace(cached, "#5 DONE 0.0s", "#5 CACHED", 1), "all 3 steps cached"},
		{strings.ReplaceAll(cached, "CACHED", "DONE 1.0s"), "built 3 steps"},
		{"", "built"},
	} {
		b := &buildLog{}
		// Written in pieces, as a pipe delivers it.
		for i := 0; i < len(tc.log); i += 7 {
			_, _ = b.Write([]byte(tc.log[i:min(i+7, len(tc.log))]))
		}
		if got := b.summary(); got != tc.want {
			t.Errorf("summary = %q, want %q", got, tc.want)
		}
		if string(b.Bytes()) != tc.log {
			t.Errorf("a failed build would not print its whole output")
		}
	}
}

func TestBuildLogKeepsTheEndOfALongBuild(t *testing.T) {
	b := &buildLog{}
	line := strings.Repeat("x", 1023) + "\n"
	for i := 0; i < 2*buildLogMax/len(line); i++ {
		_, _ = b.Write([]byte(line))
	}
	_, _ = b.Write([]byte("ERROR: failed to solve\n"))
	out := string(b.Bytes())
	if !strings.HasPrefix(out, "takt: (the build's output is cut") || !strings.HasSuffix(out, "ERROR: failed to solve\n") || len(out) > buildLogMax+100 {
		t.Errorf("kept %d bytes, starting %q", len(out), out[:60])
	}
}
