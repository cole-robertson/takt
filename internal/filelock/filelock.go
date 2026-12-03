// Package filelock takes advisory locks on a file, so processes on one
// machine (parallel `takt run` calls, workers) take turns.
package filelock

import (
	"os"
	"path/filepath"
)

// Lock blocks until it holds an exclusive lock on path, creating the file
// and its folder if needed, and returns the function that releases it.
func Lock(path string) (func(), error) { return take(path, lock) }

// LockShared blocks until it holds a shared lock on path: any number of
// holders at once, never while someone holds it exclusively.
func LockShared(path string) (func(), error) { return take(path, lockShared) }

// TryLock takes an exclusive lock on path only if nobody holds it, shared
// or exclusive, and says whether it did.
func TryLock(path string) (func(), bool) {
	unlock, err := take(path, tryLock)
	return unlock, err == nil
}

func take(path string, how func(*os.File) error) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return func() {}, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return func() {}, err
	}
	if err := how(f); err != nil {
		_ = f.Close()
		return func() {}, err
	}
	return func() {
		_ = unlock(f)
		_ = f.Close()
	}, nil
}
