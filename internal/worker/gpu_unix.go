//go:build !windows

package worker

import (
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

// deviceGIDs are the groups owning the device files at paths (a directory
// means the device files in it), root's left out: a job joins these to open
// them. Docker gives a passed device the host file's owner and mode.
func deviceGIDs(paths ...string) []int {
	seen := map[int]bool{}
	var gids []int
	add := func(p string) {
		st, err := os.Stat(p)
		if err != nil {
			return
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Gid != 0 && !seen[int(sys.Gid)] {
			seen[int(sys.Gid)] = true
			gids = append(gids, int(sys.Gid))
		}
	}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			entries, _ := os.ReadDir(p)
			for _, e := range entries {
				if e.Type()&os.ModeDevice != 0 {
					add(filepath.Join(p, e.Name()))
				}
			}
			continue
		}
		add(p)
	}
	sort.Ints(gids)
	return gids
}
