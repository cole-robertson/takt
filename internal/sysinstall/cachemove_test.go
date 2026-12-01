//go:build !windows

package sysinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// fakeCache records what moving a cache did, with a rename that crosses a
// file system boundary (EXDEV) unless told otherwise.
type fakeCache struct {
	renameErr, reflinkErr, copyErr error
	did                            []string
	asked                          string
	answer                         bool
}

func (f *fakeCache) ops(ask bool) cacheOps {
	o := cacheOps{
		rename: func(src, dst string) error {
			if f.renameErr != nil {
				return &os.LinkError{Op: "rename", Old: src, New: dst, Err: f.renameErr}
			}
			f.did = append(f.did, "rename")
			return nil
		},
		reflink: func(src, dst string) error {
			if f.reflinkErr != nil {
				return f.reflinkErr
			}
			f.did = append(f.did, "reflink")
			return nil
		},
		copy: func(src, dst string) error {
			if f.copyErr != nil {
				return f.copyErr
			}
			f.did = append(f.did, "copy")
			return nil
		},
		remove: func(p string) error { f.did = append(f.did, "remove "+filepath.Base(p)); return nil },
		size:   func(string) string { return "181G" },
	}
	if ask {
		o.ask = func(q string) bool { f.asked = q; return f.answer }
	}
	return o
}

func TestMoveCache(t *testing.T) {
	home := "/home/ann"
	src, dst := filepath.Join(home, ".cache", "takt"), filepath.Join(t.TempDir(), "var", "cache", "takt")
	for _, tc := range []struct {
		name               string
		fake               fakeCache
		src                string
		copyAsked, ask     bool
		cache, did, saying string
	}{
		{"one file system: a rename", fakeCache{}, src, false, false, dst, "rename", "moved"},
		{"btrfs subvolumes: reflinks, then the old one goes", fakeCache{renameErr: syscall.EXDEV}, src, false, false, dst, "reflink,remove takt", "by reflinks"},
		{"another disk, outside the home: kept in place", fakeCache{renameErr: syscall.EXDEV, reflinkErr: errors.New("Operation not supported")}, "/mnt/big/takt", false, false, "/mnt/big/takt", "remove takt", "stays in /mnt/big/takt"},
		{"another disk, in the home, asked yes: copied", fakeCache{renameErr: syscall.EXDEV, reflinkErr: errors.New("no"), answer: true}, src, false, true, dst, "remove takt,copy,remove takt", "copied"},
		{"--copy-cache: copied without asking", fakeCache{renameErr: syscall.EXDEV, reflinkErr: errors.New("no")}, src, true, false, dst, "remove takt,copy,remove takt", "copied"},
		{"no one to ask: said, never silent", fakeCache{renameErr: syscall.EXDEV, reflinkErr: errors.New("no")}, src, false, false, dst, "remove takt", "stays where it is"},
	} {
		f := tc.fake
		cache, said, err := moveCache(tc.src, dst, home, tc.copyAsked, f.ops(tc.ask))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cache != tc.cache || strings.Join(f.did, ",") != tc.did || len(said) != 1 || !strings.Contains(said[0], tc.saying) {
			t.Errorf("%s: cache %q, did %q, said %q", tc.name, cache, f.did, said)
		}
		if tc.ask && !strings.Contains(f.asked, "181G") {
			t.Errorf("%s: the question doesn't say the size: %q", tc.name, f.asked)
		}
	}
	// Any other failure to rename stops the move: nothing is lost quietly.
	f := fakeCache{renameErr: syscall.EACCES}
	if _, _, err := moveCache(src, dst, home, false, f.ops(false)); err == nil {
		t.Fatal("a rename that fails for another reason went on")
	}
}

// The real reflink copy: where the file system has reflinks (btrfs, XFS,
// APFS) it copies; elsewhere it fails without leaving a partial copy
// behind for moveCache to clean.
func TestReflinkCopyReal(t *testing.T) {
	src := filepath.Join(t.TempDir(), "takt")
	if err := os.MkdirAll(filepath.Join(src, "images"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(src, "images", "a"), []byte("layer"), 0o644)
	dst := filepath.Join(t.TempDir(), "takt")
	if err := reflinkCopy(src, dst); err != nil {
		t.Skipf("no reflinks here: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "images", "a")); string(b) != "layer" {
		t.Fatalf("copied %q", b)
	}
}
