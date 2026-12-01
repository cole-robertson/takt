package link

import (
	"net"
	"net/url"
	"os"
	"strings"
)

// IsLocalURL says whether a coordinator URL names this machine: a loopback
// address, one of its own addresses, or its host name (bare, .local, or a
// longer name that starts with it, as a tailnet's does). A worker whose
// coordinator URL isn't local belongs to another machine's fleet.
func IsLocalURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	return isLocalHost(u.Hostname(), hostName(), localAddrs())
}

func isLocalHost(host, self string, addrs []net.IP) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return true
		}
		for _, a := range addrs {
			if a.Equal(ip) {
				return true
			}
		}
		return false
	}
	short := func(h string) string {
		h = strings.TrimSuffix(strings.ToLower(h), ".local")
		if i := strings.IndexByte(h, '.'); i > 0 {
			h = h[:i]
		}
		return h
	}
	return self != "" && short(host) == short(self)
}

func hostName() string {
	h, _ := os.Hostname()
	return h
}

func localAddrs() []net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP)
		}
	}
	return out
}
