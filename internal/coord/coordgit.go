package coord

import (
	"sync"
	"time"

	"takt.now/takt/internal/gitship"
)

// The coordinator takes each project's snapshot into a bare repository
// with git, so without git no job from a project starts, whatever its
// machines say. Status and doctor say so, with what installs it.

var coordGit struct {
	sync.Mutex
	at  time.Time
	fix string
}

// gitMissing stands in for the machine in tests.
var gitMissing = gitship.GitMissing

// coordinatorGitFix is how to install git here when this coordinator can't
// run it, "" when it can; looked at again at most every half minute, so
// git installed after the coordinator started counts (gitship.FindGit).
func coordinatorGitFix() string {
	coordGit.Lock()
	defer coordGit.Unlock()
	if !coordGit.at.IsZero() && time.Since(coordGit.at) < 30*time.Second {
		return coordGit.fix
	}
	coordGit.fix = ""
	if missing, install := gitMissing(); missing {
		coordGit.fix = install
	}
	coordGit.at = time.Now()
	return coordGit.fix
}
