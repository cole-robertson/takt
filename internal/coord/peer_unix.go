//go:build linux || darwin

package coord

import "net"

// peerUID is the uid of the process on the other end of a Unix socket.
func peerUID(c net.Conn) (int, bool) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return -1, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, false
	}
	uid := -1
	_ = raw.Control(func(fd uintptr) { uid = sockPeerUID(int(fd)) })
	return uid, uid >= 0
}
