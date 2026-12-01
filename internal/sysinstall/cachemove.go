//go:build !windows

package sysinstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Moving a per-user install's cache (images, build caches, VM images: often
// hundreds of GB) into the system install's must never leave the system's
// empty while the old one sits unused: everything would be downloaded and
// built again. In order:
//
//  1. a rename, when both are on one file system;
//  2. a copy by reflinks (cp --reflink=always on Linux, cp -c, clonefile,
//     on macOS), when a rename can't cross a boundary within one file
//     system (btrfs subvolumes, an APFS volume group): instant, and no
//     extra space;
//  3. else, a cache outside the person's home stays where it is, given to
//     the account;
//  4. else (a home on a disk of its own) a plain copy, asked first with its
//     size, or done when --copy-cache says so; without either the
//     installer says plainly what it left and how to copy it later.

// cacheOps are what moving a cache does to the machine; tests replace them.
type cacheOps struct {
	rename  func(src, dst string) error
	reflink func(src, dst string) error // copies src to dst by reflinks only
	copy    func(src, dst string) error // a plain copy, preserving owners and times
	remove  func(path string) error
	size    func(path string) string // for people: "181G"
	ask     func(question string) bool
}

func realCacheOps(ask func(string) bool) cacheOps {
	return cacheOps{
		rename:  os.Rename,
		reflink: reflinkCopy,
		copy:    plainCopy,
		remove:  os.RemoveAll,
		size:    duSize,
		ask:     ask,
	}
}

// moveCache moves src (the person's cache) to dst (the system's), and
// returns where the system's cache is now and what to say.
func moveCache(src, dst, home string, copyAsked bool, ops cacheOps) (cache string, said []string, err error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return dst, nil, err
	}
	_ = os.Remove(dst) // empty: the caller checked
	rerr := ops.rename(src, dst)
	if rerr == nil {
		return dst, []string{"moved " + src + " -> " + dst}, nil
	}
	if !isCrossDevice(rerr) {
		return dst, nil, fmt.Errorf("moving %s to %s: %w", src, dst, rerr)
	}
	if err := ops.reflink(src, dst); err == nil {
		if err := ops.remove(src); err != nil {
			return dst, []string{fmt.Sprintf("copied %s to %s by reflinks (no extra space); couldn't remove the old one: %v", src, dst, err)}, nil
		}
		return dst, []string{"moved " + src + " -> " + dst + " (a copy by reflinks across a subvolume boundary: instant, no extra space)"}, nil
	} else {
		_ = ops.remove(dst) // whatever a partial reflink copy left
	}
	if keepCacheInPlace(src, home) {
		return src, []string{cacheNote(src)}, nil
	}
	size := ops.size(src)
	if copyAsked || (ops.ask != nil && ops.ask(fmt.Sprintf("%s (%s) is on another file system than %s, and the account can't use it in your home: copy it there now (a plain copy, it takes a while)?", src, size, dst))) {
		if err := ops.copy(src, dst); err != nil {
			_ = ops.remove(dst)
			return dst, []string{fmt.Sprintf("copying %s (%s) to %s failed (%v): it stays where it is, and Takt fills %s again as jobs need it", src, size, dst, err, dst)}, nil
		}
		if err := ops.remove(src); err != nil {
			return dst, []string{fmt.Sprintf("copied %s (%s) to %s; couldn't remove the old one: %v", src, size, dst, err)}, nil
		}
		return dst, []string{fmt.Sprintf("copied %s (%s) to %s", src, size, dst)}, nil
	}
	return dst, []string{fmt.Sprintf("%s (%s) stays where it is: it is on another file system than %s and inside your home. Takt fills %s again as jobs need it; to bring it over now: sudo cp -a %s/. %s/ && sudo chown -R takt:takt %s (then delete the old one)", src, size, dst, dst, src, dst, dst)}, nil
}

// reflinkCopy copies src to dst sharing their blocks, or fails without
// copying any data (a file system without reflinks).
func reflinkCopy(src, dst string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("cp", "-c", "-R", "-p", src, dst) // clonefile; fails where APFS can't clone
	} else {
		cmd = exec.Command("cp", "-a", "--reflink=always", src, dst)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(lastLine(string(out))))
	}
	return nil
}

func plainCopy(src, dst string) error {
	args := []string{"-a", src, dst}
	if runtime.GOOS == "darwin" {
		args = []string{"-R", "-p", src, dst}
	}
	if out, err := exec.Command("cp", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(lastLine(string(out))))
	}
	return nil
}

func duSize(p string) string {
	out, err := exec.Command("du", "-sh", p).Output()
	if f := strings.Fields(string(out)); err == nil && len(f) > 0 {
		return f[0]
	}
	return "size unknown"
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}
