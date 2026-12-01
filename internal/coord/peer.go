package coord

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/paths"
)

// On a system install the coordinator runs as Takt's own account, and the
// people who use the machine reach it over its socket. The socket is open
// to every local user (0666), and each connection is let in by who is on
// the other end, as the kernel tells it (peerUID): root, Takt's account, a
// person the installer named, or a member of Takt's group. Asking the
// kernel, not the socket file's group, means a person added to the group
// needs no new login before their agents can reach Takt.

// peerAllowed says whether the local user uid may use the coordinator.
type peerCheck struct {
	sys  paths.System
	self int

	mu   sync.Mutex
	seen map[int]peerVerdict
}

type peerVerdict struct {
	ok bool
	at time.Time
}

func newPeerCheck(sys paths.System) *peerCheck {
	return &peerCheck{sys: sys, self: os.Getuid(), seen: map[int]peerVerdict{}}
}

func (p *peerCheck) allowed(uid int) bool {
	if uid == 0 || uid == p.self {
		return true
	}
	p.mu.Lock()
	v, ok := p.seen[uid]
	p.mu.Unlock()
	if ok && time.Since(v.at) < time.Minute {
		return v.ok
	}
	verdict := p.lookup(uid)
	p.mu.Lock()
	p.seen[uid] = peerVerdict{ok: verdict, at: time.Now()}
	p.mu.Unlock()
	return verdict
}

// lookup asks the OS (id(1), which knows directory services on a Mac as
// well as /etc/group) who uid is and which groups they are in.
func (p *peerCheck) lookup(uid int) bool {
	id := strconv.Itoa(uid)
	name, err := exec.Command("id", "-un", id).Output()
	if err != nil {
		return false
	}
	if slices.Contains(p.sys.Users, strings.TrimSpace(string(name))) {
		return true
	}
	groups, err := exec.Command("id", "-Gn", id).Output()
	if err != nil {
		return false
	}
	return slices.Contains(strings.Fields(string(groups)), p.sys.Account)
}

// ownsState says whether this process may write the coordinator's state
// in stateDir itself (its git store): not a person's CLI on a system
// install, which ships snapshots over the socket as a remote one does.
func ownsState(stateDir string) bool {
	sys, ok := paths.SystemInstall()
	if !ok || filepath.Clean(stateDir) != filepath.Clean(sys.State) {
		return true
	}
	// The account's uid from id(1), which knows a Mac's directory services
	// (os/user without cgo reads /etc/passwd only). Not root either: files
	// it made there would be root's.
	out, err := exec.Command("id", "-u", sys.Account).Output()
	return err == nil && strings.TrimSpace(string(out)) == strconv.Itoa(os.Getuid())
}

// peerListener lets in the connections check allows and closes the rest.
type peerListener struct {
	net.Listener
	check *peerCheck
	logf  func(string, ...any)
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, ok := peerUID(c)
		if ok && l.check.allowed(uid) {
			return c, nil
		}
		if l.logf != nil {
			l.logf("takt: refused a connection to the coordinator's socket from uid %d: not a Takt user here (sudo takt system add-user <name>)", uid)
		}
		_ = c.Close()
	}
}
