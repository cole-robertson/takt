package coord

import (
	"strings"
	"testing"
)

// A Mac joined by the line waited on every job for git: the line never
// installed Apple's Command Line Tools, as the installer does. It does now,
// before the worker joins, so the worker's first report has git.
func TestJoinLineInstallsCommandLineToolsFirst(t *testing.T) {
	clt := strings.Index(installScript, `"$bin/takt" system command-line-tools`)
	join := strings.Index(installScript, `exec "$bin/takt" worker join`)
	if clt < 0 || join < 0 || clt > join {
		t.Fatalf("the Command Line Tools at %d, the join at %d", clt, join)
	}
}
