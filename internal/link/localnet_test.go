package link

import (
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

func dialErr(ip string, errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 7743},
		Err: &os.SyscallError{Syscall: "connect", Err: errno}}
}

// On a Mac, "no route to host" to a LAN address with a route to it is
// macOS's Local Network privacy, and the error says what to allow. Any
// other dial error, address, or OS stays as it was.
func TestLocalNetworkError(t *testing.T) {
	old := routeExists
	defer func() { routeExists = old }()
	route := true
	routeExists = func(net.IP) bool { return route }

	err := asLocalNetworkError("darwin", dialErr("192.168.1.10", syscall.EHOSTUNREACH))
	var ln *LocalNetworkError
	if !errors.As(err, &ln) || !strings.Contains(err.Error(), "System Settings > Privacy & Security > Local Network") || !errors.Is(err, syscall.EHOSTUNREACH) {
		t.Fatalf("blocked LAN dial: %v", err)
	}
	for name, e := range map[string]error{
		"linux":      asLocalNetworkError("linux", dialErr("192.168.1.10", syscall.EHOSTUNREACH)),
		"tailnet":    asLocalNetworkError("darwin", dialErr("100.101.102.103", syscall.EHOSTUNREACH)),
		"refused":    asLocalNetworkError("darwin", dialErr("192.168.1.10", syscall.ECONNREFUSED)),
		"not a dial": asLocalNetworkError("darwin", syscall.EHOSTUNREACH),
		"no route there": func() error {
			route = false
			defer func() { route = true }()
			return asLocalNetworkError("darwin", dialErr("10.0.0.5", syscall.EHOSTUNREACH))
		}(),
	} {
		if errors.As(e, &ln) {
			t.Errorf("%s: taken for Local Network privacy: %v", name, e)
		}
	}
}

// A refused LAN dial marks the worker blocked; a link to a LAN address
// clears it, a tailnet link doesn't.
func TestNoteDial(t *testing.T) {
	defer localNetworkBlocked.Store(false)
	var changes []bool
	note := func(b bool) { changes = append(changes, b) }
	blocked := &LocalNetworkError{Addr: "192.168.1.10", Err: syscall.EHOSTUNREACH}

	noteDial(blocked, nil, note)
	noteDial(blocked, nil, note) // no change, no news
	if !LocalNetworkBlocked() || len(changes) != 1 || !changes[0] {
		t.Fatalf("after a blocked dial: %v %v", LocalNetworkBlocked(), changes)
	}
	noteDial(nil, &net.TCPAddr{IP: net.ParseIP("100.101.102.103"), Port: 7743}, note)
	if !LocalNetworkBlocked() {
		t.Error("a tailnet link cleared it")
	}
	noteDial(nil, &net.TCPAddr{IP: net.ParseIP("192.168.1.10"), Port: 7743}, note)
	if LocalNetworkBlocked() || len(changes) != 2 || changes[1] {
		t.Errorf("after a LAN link: %v %v", LocalNetworkBlocked(), changes)
	}
}
