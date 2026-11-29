// Package filelock takes an exclusive advisory lock on a file, so processes
// on one machine (parallel `takt run` calls, workers) take turns.
package filelock

import (
	"os"
	"path/filepath"
)

// Lock blocks until it holds an exclusive lock on path, creating the file
// and its folder if needed, and returns the function that releases it.
func Lock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return func() {}, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return func() {}, err
	}
	if err := lock(f); err != nil {
		_ = f.Close()
		return func() {}, err
	}
	return func() {
		_ = unlock(f)
		_ = f.Close()
	}, nil
}
