package worker

import (
	"strings"
	"testing"
)

// A Mac's system install offers no macOS VMs (Virtualization runs macOS
// guests only in a logged-in session) and says why; a per-user install, a
// Linux machine, or an operator who says try anyway, sees no block.
func TestMacOSVMsBlockedOnASystemInstall(t *testing.T) {
	if why := macOSVMsBlockedOn("darwin", true, ""); !strings.Contains(why, "logged-in session") {
		t.Fatalf("system install: %q", why)
	}
	for _, tc := range []struct {
		goos   string
		system bool
		try    string
	}{{"darwin", false, ""}, {"linux", true, ""}, {"darwin", true, "1"}} {
		if why := macOSVMsBlockedOn(tc.goos, tc.system, tc.try); why != "" {
			t.Errorf("%+v: blocked: %q", tc, why)
		}
	}
}
