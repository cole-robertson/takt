//go:build linux || darwin

package coord

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"takt.now/takt/internal/paths"
)

// The socket of a system install lets in root, its own account and Takt's
// people, by the uid the kernel reports, and no one else.
func TestPeerCheck(t *testing.T) {
	p := newPeerCheck(paths.System{Account: "takt-no-such-group", Users: []string{"no-such-person"}})
	if !p.allowed(0) || !p.allowed(os.Getuid()) {
		t.Fatal("root and the coordinator's own account are let in")
	}
	if p.allowed(65534) { // nobody
		t.Fatal("a user who isn't Takt's is let in")
	}
}

func TestPeerListenerSeesOwnUID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pl := &peerListener{Listener: ln, check: newPeerCheck(paths.System{Account: "takt"})}
	done := make(chan int, 1)
	go func() {
		c, err := pl.Accept()
		if err != nil {
			done <- -2
			return
		}
		uid, _ := peerUID(c)
		c.Close()
		done <- uid
	}()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := <-done; got != os.Getuid() {
		t.Fatalf("peer uid %d, want %d", got, os.Getuid())
	}
}
