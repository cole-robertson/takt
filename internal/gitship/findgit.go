package gitship

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// A Windows service keeps the environment services.exe had at boot, so
// Takt's services, started by setup before winget installed Git for
// Windows, would not find git until Windows restarted; restarting the
// service doesn't help. FindGit looks where Windows puts it now instead.

// windowsGitDirs and setPath stand in for the machine in tests.
var (
	windowsGitDirs = windowsGitDirsNow
	setPath        = func(v string) { _ = os.Setenv("PATH", v) }
	findGitMu      sync.Mutex
)

// FindGit makes git runnable by this process and the programs it starts,
// and says whether it is. Where git isn't on the PATH, on Windows, it
// looks in the machine's and the user's Path as the registry has them now
// and in Git for Windows' own folders, and adds the first folder with
// git.exe to this process's PATH. Every place Takt runs git asks it
// first: a coordinator's snapshots, a worker's checkouts and readiness,
// doctor.
func FindGit() bool {
	return findGit(runtime.GOOS)
}

func findGit(goos string) bool {
	if _, err := lookPath("git"); err == nil {
		return true
	}
	if goos != "windows" {
		return false
	}
	findGitMu.Lock()
	defer findGitMu.Unlock()
	dir := gitDirAmong(windowsGitDirs())
	if dir == "" {
		return false
	}
	setPath(pathWith(os.Getenv("PATH"), dir))
	_, err := lookPath("git")
	return err == nil
}

// gitDirAmong is the first of dirs that holds git.exe, or "".
func gitDirAmong(dirs []string) string {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if st, err := os.Stat(filepath.Join(d, "git.exe")); err == nil && !st.IsDir() {
			return d
		}
	}
	return ""
}

// pathWith is path with dir added at its end, unless it has it already.
func pathWith(path, dir string) string {
	for _, p := range filepath.SplitList(path) {
		if strings.EqualFold(filepath.Clean(p), filepath.Clean(dir)) {
			return path
		}
	}
	if path == "" {
		return dir
	}
	return path + string(os.PathListSeparator) + dir
}

// gitFolders are Git for Windows' own folders under the machine's program
// folder and the person's (a per-user install), checked even when no Path
// names them.
func gitFolders(programFiles, localAppData string) []string {
	var out []string
	if programFiles != "" {
		out = append(out, filepath.Join(programFiles, "Git", "cmd"))
	}
	if localAppData != "" {
		out = append(out, filepath.Join(localAppData, "Programs", "Git", "cmd"))
	}
	return out
}
