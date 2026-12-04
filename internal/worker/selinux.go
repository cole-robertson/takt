//go:build !windows

package worker

import (
	"os"
	"strings"
)

// SELinux (Fedora, RHEL and its rebuilds, enforcing by default) keeps a
// container (container_t) from a host folder that isn't labelled for
// containers. Takt's cache, its checkouts and its mirrors are var_t or
// cache_home_t, so on a fresh Fedora every container job failed at once:
// "chown: /takt-cache: Permission denied", then exit 126 on the checkout.
//
// So where SELinux is on, every folder Takt binds into a container carries
// Docker's relabel option. It is the lower-case z, the shared label: the
// cache, the mirrors' objects and the cargo target are used by many jobs'
// containers at once, and the private label (Z) would give each container
// its own and lock the others out. --mount has no relabel option, so binds
// go as -v instead. The label stays on the files, and the host's own
// programs (the worker, git) still read and write them.

// selinuxEnabled says whether SELinux is on here, enforcing or permissive
// (permissive turns enforcing with setenforce, without a restart): the
// kernel has /sys/fs/selinux/enforce only then. Tests replace it.
var selinuxEnabled = func() bool {
	_, err := os.Stat("/sys/fs/selinux/enforce")
	return err == nil
}

// bindVolume is docker run's -v value binding host folder src at dst,
// read-only when ro, relabelled for containers where SELinux is on.
func bindVolume(src, dst string, ro bool) string {
	var opts []string
	if ro {
		opts = append(opts, "ro")
	}
	if selinuxEnabled() {
		opts = append(opts, "z")
	}
	v := src + ":" + dst
	if len(opts) > 0 {
		v += ":" + strings.Join(opts, ",")
	}
	return v
}

// mountArgs are docker run's arguments for mounts, given as --mount specs:
// where SELinux is on, a plain bind goes as -v with the relabel option
// (bindVolume), anything else as it is.
func mountArgs(mounts []string) []string {
	relabel := selinuxEnabled()
	var args []string
	for _, m := range mounts {
		if relabel {
			if src, dst, ro, ok := plainBind(m); ok {
				args = append(args, "-v", bindVolume(src, dst, ro))
				continue
			}
		}
		args = append(args, "--mount", m)
	}
	return args
}

// plainBind reads a --mount spec that is a bind of src at dst, maybe
// read-only, and nothing else -v can't say.
func plainBind(m string) (src, dst string, ro, ok bool) {
	bind := false
	for _, kv := range strings.Split(m, ",") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "type":
			bind = v == "bind"
		case "src", "source":
			src = v
		case "dst", "destination", "target":
			dst = v
		case "readonly", "ro":
			ro = v == "" || v == "true" || v == "1"
		default:
			return "", "", false, false
		}
	}
	if !bind || src == "" || dst == "" || strings.Contains(src, ":") || strings.Contains(dst, ":") {
		return "", "", false, false
	}
	return src, dst, ro, true
}
