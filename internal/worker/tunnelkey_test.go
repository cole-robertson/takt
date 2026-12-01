package worker

import (
	"os"
	"path/filepath"
	"testing"
)

// Uninstalling takes out the coordinator's tunnel key line, and only it.
func TestRemoveTunnelKey(t *testing.T) {
	home := t.TempDir()
	p := filepath.Join(home, ".ssh", "authorized_keys")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	keys := "ssh-ed25519 AAAAmine me@laptop\nrestrict,port-forwarding,permitlisten=\"127.0.0.1:7743\",command=\"/bin/false\" ssh-ed25519 AAAAtakt takt-tunnel\nssh-rsa AAAAother other\n"
	if err := os.WriteFile(p, []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}
	removeTunnelKey(home)
	b, _ := os.ReadFile(p)
	if want := "ssh-ed25519 AAAAmine me@laptop\nssh-rsa AAAAother other\n"; string(b) != want {
		t.Fatalf("authorized_keys:\n%s", b)
	}
}
