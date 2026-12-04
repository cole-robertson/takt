package gitship

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

// windowsGitDirsNow are the folders a program started now would search for
// git: the machine's Path and the user's, as the registry has them (not as
// this process got them at its start), then Git for Windows' own folders.
func windowsGitDirsNow() []string {
	var dirs []string
	for _, k := range []struct {
		root registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{registry.CURRENT_USER, "Environment"},
	} {
		dirs = append(dirs, filepath.SplitList(registryPath(k.root, k.path))...)
	}
	pf := os.Getenv("ProgramW6432") // the 64-bit one, even from a 32-bit process
	if pf == "" {
		pf = os.Getenv("ProgramFiles")
	}
	return append(dirs, gitFolders(pf, os.Getenv("LOCALAPPDATA"))...)
}

// registryPath is the Path value under root\path, its %VARS% expanded.
func registryPath(root registry.Key, path string) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue("Path")
	if err != nil {
		return ""
	}
	if x, err := registry.ExpandString(v); err == nil {
		v = x
	}
	return v
}
