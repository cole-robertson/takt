package coord

import "golang.org/x/sys/unix"

func sockPeerUID(fd int) int {
	u, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return -1
	}
	return int(u.Uid)
}
