package main

import (
	"os/exec"
	"runtime"

	"takt.now/takt/internal/gitship"
)

// windowsGitPlan says how setup gets Git for Windows, which jobs check
// their code out with: "" when it is here (or this isn't Windows),
// "winget" when winget installs it, "manual" when winget isn't usable (a
// new Windows registers it a few minutes after the first sign-in).
func windowsGitPlan() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	if gitship.FindGit() {
		return ""
	}
	if _, err := exec.LookPath("winget"); err == nil {
		return "winget"
	}
	return "manual"
}
