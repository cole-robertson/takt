package coord

import (
	"testing"
	"time"
)

// The coordinator says how to install git when it has none, and notices
// git installed after it started within half a minute.
func TestCoordinatorGitFix(t *testing.T) {
	old := gitMissing
	t.Cleanup(func() {
		gitMissing = old
		coordGit.at = time.Time{}
	})
	missing := true
	gitMissing = func() (bool, string) {
		if missing {
			return true, "install git (sudo dnf install git)"
		}
		return false, ""
	}
	coordGit.at = time.Time{}
	if got := coordinatorGitFix(); got != "install git (sudo dnf install git)" {
		t.Errorf("no git: %q", got)
	}
	missing = false
	if got := coordinatorGitFix(); got == "" {
		t.Error("looked again before half a minute")
	}
	coordGit.at = time.Now().Add(-time.Minute)
	if got := coordinatorGitFix(); got != "" {
		t.Errorf("git installed since: %q", got)
	}
}
