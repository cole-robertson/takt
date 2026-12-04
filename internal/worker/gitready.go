//go:build !windows

package worker

import (
	"os"
	"runtime"
	"sync"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

// A worker gets each job's code with git (it unpacks the job's snapshot
// into a mirror and checks it out), so a machine without git would take
// jobs and lose every one. Cloud images of Fedora and Arch ship without
// it, and a stock Mac has only the stub in /usr/bin that asks to install
// Apple's Command Line Tools. Windows says the same through its "git"
// feature (winprobe_windows.go).

var (
	gitReadyMu sync.Mutex
	gitReadyAt time.Time
	gitReadyOK bool
)

// gitPresent says whether this worker can run git, checked at most every
// half minute: installing it needs no restart.
func gitPresent() bool {
	gitReadyMu.Lock()
	defer gitReadyMu.Unlock()
	if time.Since(gitReadyAt) < 30*time.Second {
		return gitReadyOK
	}
	gitReadyAt, gitReadyOK = time.Now(), gitship.Installed()
	return gitReadyOK
}

// gitReadiness is the note for a machine without git, or false when it has
// it.
func gitReadiness() (model.ReadyItem, bool) {
	if gitPresent() {
		return model.ReadyItem{}, false
	}
	release, _ := os.ReadFile("/etc/os-release")
	return GitMissing(runtime.GOOS, string(release)), true
}

// GitMissing is the readiness item for a machine on goos (with
// /etc/os-release's text, on Linux) that has no git: it takes no job that
// ships code until someone installs it.
func GitMissing(goos, release string) model.ReadyItem {
	return model.ReadyItem{What: model.GitReadyWhat, Detail: "isn't installed; jobs get their code with it", Fix: gitship.InstallCommandFor(goos, release), Blocking: true}
}
