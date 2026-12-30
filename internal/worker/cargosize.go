package worker

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// What a job's build adds to the disk stays there after it, in its cargo
// target dir. Measured as the job ends, it tells the scheduler how much room
// such a job needs, and a dir over its cap goes within minutes, not after
// the next hourly measurement: a busy project filled a disk in between.

// cargoTargetSize is the file in an idle cargo target dir that says how many
// bytes the dir takes. A job takes the file away as it starts and leaves a
// new one as it ends, so a dir with one is idle.
const cargoTargetSize = ".takt-size"

// cargoMeasureWait is how long a job's end may wait for the measurement: a
// second or so for tens of GB just built. A slower disk leaves it to the
// hourly one.
const cargoMeasureWait = 15 * time.Second

// takeCargoTargetSize is the size of dir before a job builds in it. known is
// false when nobody measured what is in it: the job before was cut off, or
// ran under an older Takt.
func takeCargoTargetSize(dir string) (bytes uint64, known bool) {
	if n, ok := readCargoTargetSize(dir); ok {
		_ = os.Remove(filepath.Join(dir, cargoTargetSize))
		return n, true
	}
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".takt-") {
			return 0, false
		}
	}
	return 0, err == nil // a new one
}

func readCargoTargetSize(dir string) (uint64, bool) {
	data, err := os.ReadFile(filepath.Join(dir, cargoTargetSize))
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	return n, err == nil
}

// leaveCargoTarget measures dir as the job that built in it ends, marks it
// when it is over its cap, and returns the MB the job added: at least 1, as
// 0 says it wasn't measured.
func leaveCargoTarget(dir string, before uint64, known bool) (addedMB int) {
	ctx, cancel := context.WithTimeout(context.Background(), cargoMeasureWait)
	defer cancel()
	size, ok := dirBytesWithin(ctx, dir)
	if !ok {
		return 0
	}
	// The dir's time says when a job last took it: these files don't count.
	if info, err := os.Stat(dir); err == nil {
		defer func() { _ = os.Chtimes(dir, time.Now(), info.ModTime()) }()
	}
	if _, disk, _, ok := statDisk(dir); ok && size > cargoTargetCap(disk) {
		_ = os.WriteFile(filepath.Join(dir, cargoTargetFull), nil, 0o644)
	}
	_ = os.WriteFile(filepath.Join(dir, cargoTargetSize), []byte(strconv.FormatUint(size, 10)+"\n"), 0o644)
	if !known {
		return 0
	}
	if size <= before {
		return 1
	}
	return max(int((size-before)>>20), 1)
}

// idleCargoTargets is what the cargo target dirs no job builds in take:
// room a pass makes when the disk runs short, so a job may count on it.
// full says whether one of them is over its cap, and can go now.
func idleCargoTargets(root string) (bytes uint64, full bool) {
	sizes, _ := filepath.Glob(filepath.Join(root, "cache", "*", cargoTarget+"*", cargoTargetSize))
	for _, path := range sizes {
		dir := filepath.Dir(path)
		if n, ok := readCargoTargetSize(dir); ok {
			bytes += n
			full = full || fileExists(filepath.Join(dir, cargoTargetFull))
		}
	}
	return bytes, full
}
