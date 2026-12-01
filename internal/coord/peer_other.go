//go:build !linux && !darwin

package coord

import "net"

// peerUID: Windows lets in whom the socket folder's ACL lets in (the
// installer grants the people it names); other systems have no check.
func peerUID(net.Conn) (int, bool) { return -1, false }
