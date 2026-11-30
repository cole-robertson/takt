package paths

import "golang.org/x/sys/windows"

// DiskSpace is the free and total bytes of the disk dir is on; ok is false
// when dir can't be read.
func DiskSpace(dir string) (free, size uint64, ok bool) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, false
	}
	var totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &size, &totalFree); err != nil {
		return 0, 0, false
	}
	return free, size, true
}
