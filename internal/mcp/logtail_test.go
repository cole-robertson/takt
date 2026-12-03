package mcpserver

import (
	"fmt"
	"strings"
	"testing"
)

// A short suite's log ends in a few lines of its own after a long image
// build: log_tail is those lines, not the build's.
func TestJobTailIsTheCommandsOwnOutput(t *testing.T) {
	var b strings.Builder
	b.WriteString("takt: app:abc isn't in the coordinator's registry for arm64 yet; building it here\ntakt: building app:abc from Dockerfile\n")
	for i := range 200 {
		fmt.Fprintf(&b, "#%d apt-get install line %d\n", i, i)
	}
	b.WriteString("takt: running in app:abc as uid 1000\n3 runs, 9 assertions, 0 failures\n")
	got := jobTail(b.String(), 60, 60)
	if got != "takt: running in app:abc as uid 1000\n3 runs, 9 assertions, 0 failures" {
		t.Fatalf("tail %q", got)
	}

	// Still building: the build is one line and its last few.
	building := strings.TrimSuffix(b.String(), "takt: running in app:abc as uid 1000\n3 runs, 9 assertions, 0 failures\n")
	got = jobTail(building, 15, 5)
	if !strings.Contains(got, "takt: building app:abc from Dockerfile\n... (195 lines of image build output)\n#195 apt-get") || strings.Contains(got, "#194 ") {
		t.Fatalf("building tail %q", got)
	}

	// A log with neither (a --here job) is its tail as it is.
	if got := jobTail("a\nb\nc\n", 2, 2); got != "... (1 lines omitted)\nb\nc" {
		t.Fatalf("plain tail %q", got)
	}
}
