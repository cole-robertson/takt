//go:build !windows

package gitship

// windowsGitDirsNow: only Windows looks beyond the PATH for git.
func windowsGitDirsNow() []string { return nil }
