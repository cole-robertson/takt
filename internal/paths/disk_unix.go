//go:build !windows

package paths

import "syscall"

// DiskSpace is the free and total bytes of the disk dir is on; ok is false
// when dir can't be read.
func DiskSpace(dir string) (free, size uint64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), true
}
