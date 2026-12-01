//go:build linux

package worker

import (
	"net"
	"path/filepath"
	"testing"
)

// A process with no login session (a job's runner in the Mac's Linux VM
// under a system install) has no user bus: Takt then starts what it would
// start in the user manager as processes of their own instead.
func TestUserBusPath(t *testing.T) {
	rt := t.TempDir()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if got := userBusPath(env(map[string]string{"XDG_RUNTIME_DIR": rt}), 1<<30); got != "" {
		t.Fatalf("no bus, yet %q", got)
	}
	l, err := net.Listen("unix", filepath.Join(rt, "bus"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := userBusPath(env(map[string]string{"XDG_RUNTIME_DIR": rt}), 1<<30); got != filepath.Join(rt, "bus") {
		t.Fatalf("the runtime dir's bus: %q", got)
	}
	if got := userBusPath(env(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=" + filepath.Join(rt, "bus") + ",guid=x"}), 1<<30); got != filepath.Join(rt, "bus") {
		t.Fatalf("the bus address's: %q", got)
	}
}
