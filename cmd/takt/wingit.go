package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// windowsGitPlan says how setup gets Git for Windows, which jobs check
// their code out with: "" when it is here (or this isn't Windows),
// "winget" when winget installs it, "manual" when winget isn't usable (a
// new Windows registers it a few minutes after the first sign-in).
func windowsGitPlan() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	if _, err := exec.LookPath("git"); err == nil {
		return ""
	}
	for _, env := range []string{"ProgramFiles", "LOCALAPPDATA"} {
		dir := os.Getenv(env)
		if dir == "" {
			continue
		}
		for _, sub := range []string{`Git\cmd\git.exe`, `Programs\Git\cmd\git.exe`} {
			if _, err := os.Stat(filepath.Join(dir, sub)); err == nil {
				return ""
			}
		}
	}
	if _, err := exec.LookPath("winget"); err == nil {
		return "winget"
	}
	return "manual"
}
