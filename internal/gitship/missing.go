package gitship

import (
	"errors"
	"os"
	"runtime"
)

// GitMissing says whether this machine has no git to run, and if so how to
// install it: a folder there can't be a git repository then, and "git init
// there" can't help. A Mac's /usr/bin/git without the Command Line Tools is
// only a stub that asks for them.
func GitMissing() (missing bool, install string) {
	release := ""
	if runtime.GOOS == "linux" {
		b, _ := os.ReadFile("/etc/os-release")
		release = string(b)
	}
	return gitMissing(runtime.GOOS, release)
}

func gitMissing(goos, release string) (bool, string) {
	if installed(goos) {
		return false, ""
	}
	if goos == "windows" {
		return true, "install Git for Windows (" + InstallCommandFor(goos, release) + "), then open a new window"
	}
	return true, "install git (" + InstallCommandFor(goos, release) + ")"
}

// needGit is the error for this machine having no git to run, nil when it
// has: a coordinator without it takes no snapshot, and says what installs it
// rather than that an executable isn't in %PATH%.
func needGit() error {
	if FindGit() {
		return nil
	}
	_, install := GitMissing()
	return errors.New("this machine has no git: " + install)
}
