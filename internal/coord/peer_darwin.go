package coord

import "golang.org/x/sys/unix"

func sockPeerUID(fd int) int {
	x, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return -1
	}
	return int(x.Uid)
}
