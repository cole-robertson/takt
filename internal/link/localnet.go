package link

import (
	"errors"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
)

// macOS's Local Network privacy (macOS 15 on) keeps a program the person
// hasn't allowed off the local network: its connections to a LAN address
// fail at once with "no route to host", although the route is there and
// every other program reaches the address. A worker that a LaunchAgent
// starts gets no prompt for it on a Mac nobody watches, so it would retry
// for ever and say only "no route to host". The worker tells it apart and
// says what to do: its log, the installer's first job and the machine's
// status say so.

// LocalNetworkFix is what the person does about it.
const LocalNetworkFix = "allow takt in System Settings > Privacy & Security > Local Network"

// LocalNetworkError is a dial to the coordinator that macOS's Local
// Network privacy refused.
type LocalNetworkError struct {
	Addr string
	Err  error
}

func (e *LocalNetworkError) Error() string {
	return fmt.Sprintf("%v: macOS keeps takt off the local network; %s", e.Err, LocalNetworkFix)
}

func (e *LocalNetworkError) Unwrap() error { return e.Err }

// localNetworkBlocked is set while the last dial to a LAN address was
// refused that way, and cleared once a link to a LAN address comes up.
var localNetworkBlocked atomic.Bool

// LocalNetworkBlocked says whether macOS keeps this worker off the local
// network now.
func LocalNetworkBlocked() bool { return localNetworkBlocked.Load() }

// routeExists says whether the system has a route to ip: route -n get
// names the interface it would use.
var routeExists = func(ip net.IP) bool {
	out, err := exec.Command("route", "-n", "get", ip.String()).Output()
	return err == nil && strings.Contains(string(out), "interface:")
}

// isLAN says whether ip is on a local network, where Local Network privacy
// applies: private and link-local addresses (a tailnet's 100.64/10 isn't).
func isLAN(ip net.IP) bool {
	return ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// asLocalNetworkError returns err as a LocalNetworkError when it is macOS
// refusing a LAN dial on goos, and err itself otherwise.
func asLocalNetworkError(goos string, err error) error {
	if goos != "darwin" || err == nil || !errors.Is(err, syscall.EHOSTUNREACH) {
		return err
	}
	var op *net.OpError
	if !errors.As(err, &op) {
		return err
	}
	tcp, ok := op.Addr.(*net.TCPAddr)
	if !ok || !isLAN(tcp.IP) || !routeExists(tcp.IP) {
		return err
	}
	return &LocalNetworkError{Addr: tcp.IP.String(), Err: err}
}

// noteDial records what a dial says about Local Network privacy: a refused
// LAN dial sets it, a link to a LAN address clears it. onChange hears of
// each change.
func noteDial(err error, remote net.Addr, onChange func(bool)) {
	was := localNetworkBlocked.Load()
	var ln *LocalNetworkError
	switch {
	case errors.As(err, &ln):
		localNetworkBlocked.Store(true)
	case err == nil && remote != nil:
		if tcp, ok := remote.(*net.TCPAddr); ok && isLAN(tcp.IP) {
			localNetworkBlocked.Store(false)
		}
	}
	if now := localNetworkBlocked.Load(); now != was && onChange != nil {
		onChange(now)
	}
}

// dialGOOS is the OS the dial errors come from (tests set another).
var dialGOOS = runtime.GOOS
