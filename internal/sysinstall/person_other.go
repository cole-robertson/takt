//go:build !darwin

package sysinstall

import (
	"os/user"
	"strconv"
)

// LookupPerson is name's home and ids.
func LookupPerson(name string) (home string, uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return "", 0, 0, err
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return u.HomeDir, uid, gid, nil
}
