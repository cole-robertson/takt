package worker

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// The disk policy on a Windows machine that runs jobs natively: its jobs'
// checkouts and their records, and the projects' caches in Takt's cache
// directory (%LOCALAPPDATA%\takt\cache). There is no Docker and no VM
// image to tidy here.

func newTidyEnv(_ context.Context, root string, measure bool) *tidyEnv {
	disks := diskSet{}
	e := &tidyEnv{now: time.Now(), root: root, jobs: filepath.Dir(JobRuntimeDir("job", 0)), cacheDisk: disks.at("the cache disk", root)}
	if measure {
		e.measure(context.Background())
	}
	return e
}

func (e *tidyEnv) steps() []tidyStep {
	return []tidyStep{{"checkouts", e.checkoutItems}, {"mirrors", e.mirrorItems}, {"caches", e.cacheItems}}
}

// statDisk is the free and total bytes of the disk path is on, and that
// disk's volume.
func statDisk(path string) (free, size uint64, dev string, ok bool) {
	free, size, ok = paths.DiskSpace(path)
	return free, size, strings.ToLower(filepath.VolumeName(path)), ok
}

// dirBytes is what the files under dir take.
func dirBytes(dir string) uint64 {
	var total uint64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += uint64(info.Size())
		}
		return nil
	})
	return total
}

// removeCache deletes a checkout or a cache. Git writes its objects
// read-only, which Windows won't delete until they are writable again.
func removeCache(_ context.Context, path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil {
			_ = os.Chmod(p, 0o666) // on Windows this clears the read-only attribute
		}
		return nil
	})
	return os.RemoveAll(path)
}

// tidyElsewhere tidies Takt's WSL distro, where this machine runs its
// container jobs, when it runs.
func tidyElsewhere(ctx context.Context, log io.Writer) tidyReport {
	out, err := wslTidy(ctx)
	return readVMTidy(out, err, log)
}

func dockerDiskShort(context.Context) bool { return false }

func dockerDiskSpace(context.Context) (free, size uint64, ok bool) { return 0, 0, false }
