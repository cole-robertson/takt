package gitship

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Windows service started before winget installed Git for Windows keeps
// its boot-time PATH: Takt finds git where the registry's Path, or Git for
// Windows' own folder, says it is now, and adds that folder to its PATH so
// git and what git starts run.
func TestFindGitLooksBeyondABootTimePath(t *testing.T) {
	oldLook, oldDirs, oldSet := lookPath, windowsGitDirs, setPath
	t.Cleanup(func() { lookPath, windowsGitDirs, setPath = oldLook, oldDirs, oldSet })

	root := t.TempDir()
	empty := filepath.Join(root, "System32")
	gitCmd := filepath.Join(root, "Git", "cmd")
	for _, d := range []string{empty, gitCmd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitCmd, "git.exe"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", empty)
	setPath = func(v string) { os.Setenv("PATH", v) }
	lookPath = func(string) (string, error) {
		for _, d := range filepath.SplitList(os.Getenv("PATH")) {
			if d == gitCmd {
				return filepath.Join(d, "git.exe"), nil
			}
		}
		return "", errors.New(`exec: "git": executable file not found in %PATH%`)
	}

	windowsGitDirs = func() []string { return []string{"", empty, gitCmd} }
	if !findGit("windows") {
		t.Fatal("git in a folder the registry names now wasn't found")
	}
	if path := os.Getenv("PATH"); !strings.HasSuffix(path, gitCmd) || !strings.HasPrefix(path, empty) {
		t.Errorf("PATH %q: want the boot-time one with %s added", path, gitCmd)
	}
	if !installed("windows") {
		t.Error("installed says no once git is found")
	}

	// Found once, it stays: no folder is added twice.
	before := os.Getenv("PATH")
	if !findGit("windows") || os.Getenv("PATH") != before {
		t.Errorf("PATH changed again: %q", os.Getenv("PATH"))
	}

	// Nowhere: still missing, and what installs it is said.
	t.Setenv("PATH", empty)
	windowsGitDirs = func() []string { return []string{empty} }
	if findGit("windows") {
		t.Error("found git where there is none")
	}
	if os.Getenv("PATH") != empty {
		t.Errorf("PATH changed with no git found: %q", os.Getenv("PATH"))
	}
	if missing, install := gitMissing("windows", ""); !missing || !strings.Contains(install, "winget install --id Git.Git") {
		t.Errorf("missing: %v %q", missing, install)
	}

	// Elsewhere, only the PATH counts.
	windowsGitDirs = func() []string { return []string{gitCmd} }
	if findGit("linux") {
		t.Error("linux looked beyond its PATH")
	}
}

func TestGitFoldersAndPathWith(t *testing.T) {
	got := gitFolders(`C:\Program Files`, `C:\Users\a\AppData\Local`)
	if len(got) != 2 || !strings.Contains(got[0], "Git") || !strings.Contains(got[1], "Programs") {
		t.Errorf("gitFolders: %q", got)
	}
	if len(gitFolders("", "")) != 0 {
		t.Error("folders from no variables")
	}
	sep := string(os.PathListSeparator)
	if got := pathWith("a"+sep+"b", "b"); got != "a"+sep+"b" {
		t.Errorf("pathWith added a folder it has: %q", got)
	}
	if got := pathWith("a", "c"); got != "a"+sep+"c" {
		t.Errorf("pathWith: %q", got)
	}
	if got := pathWith("", "c"); got != "c" {
		t.Errorf("pathWith empty: %q", got)
	}
}
