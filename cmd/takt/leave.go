package main

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"takt.now/takt/internal/link"
)

// What takt uninstall does past removing Takt's own install: it tells the
// coordinator a worker joined that the machine left, removes the takt a
// person's ~/.local/bin holds and their Takt config, and says whether a
// takt is still on the PATH.

// goneLine is takt uninstall's last line. joined says this machine was a
// worker of another machine's coordinator (cfg); leaveErr is how telling
// that coordinator went.
func goneLine(cfg link.WorkerConfig, joined bool, leaveErr error) string {
	if !joined {
		return "takt: Takt is gone from this machine."
	}
	host := coordinatorHost(cfg)
	if leaveErr == nil {
		return fmt.Sprintf("takt: Takt is gone from this machine, and its coordinator on %s forgot %s.", host, cfg.Name)
	}
	return fmt.Sprintf("takt: Takt is gone from this machine. Its coordinator on %s couldn't be told (%v): takt remove %s there forgets it.", host, leaveErr, cfg.Name)
}

// coordinatorHost is the host cfg reaches its coordinator at, for a person
// to find it by.
func coordinatorHost(cfg link.WorkerConfig) string {
	if u, err := url.Parse(cfg.URL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "its machine"
}

// coordinatorHere says whether cfg's coordinator is on this machine (a
// loopback address): it goes with this uninstall, so there is no one left
// to tell, even where its coordinator was started by hand.
func coordinatorHere(cfg link.WorkerConfig) bool {
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// personLeftovers are what Takt put in a person's home that a
// whole-machine uninstall removes too: the takt in their ~/.local/bin (a
// link to the system's, or a program an installer run again put there),
// and their Takt config.
func personLeftovers(home, goos string) []string {
	var out []string
	if bin := filepath.Join(home, ".local", "bin", "takt"); isTaktProgram(bin) {
		out = append(out, bin)
	}
	cfg := filepath.Join(home, ".config", "takt")
	if goos == "darwin" {
		cfg = filepath.Join(home, "Library", "Application Support", "takt")
	}
	if _, err := os.Lstat(cfg); err == nil {
		out = append(out, cfg)
	}
	return out
}

// isTaktProgram says whether p is a takt: a link named takt, or a program
// built from Takt's module, never some other tool of that name.
func isTaktProgram(p string) bool {
	st, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if st.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(p)
		return err == nil && filepath.Base(target) == "takt"
	}
	if !st.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(p)
	return err == nil && bytes.Contains(data, []byte("takt.now/takt/"))
}

// stillOnPath says where a takt is still found once Takt is gone, "" when
// none is, or it is kept, which uninstall said already: one a package
// manager or another installer put there.
func stillOnPath(kept string) string {
	p, err := exec.LookPath("takt")
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil && kept != "" {
		if k, err := filepath.EvalSymlinks(kept); err == nil && k == real {
			return ""
		}
	}
	how := "remove it the way it was installed"
	if runtime.GOOS == "linux" && strings.HasPrefix(p, "/usr/bin/") {
		how = "remove it with the package manager that installed it"
	}
	return fmt.Sprintf("takt: a takt is still at %s: %s", p, how)
}
