package link

import (
	"net"
	"testing"
)

func TestIsLocalHost(t *testing.T) {
	addrs := []net.IP{net.ParseIP("192.168.1.20"), net.ParseIP("100.64.0.7")}
	for _, tc := range []struct {
		host  string
		local bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"localhost", true},
		{"192.168.1.20", true},
		{"100.64.0.7", true},
		{"workstation", true},
		{"workstation.local", true},
		{"WORKSTATION.tail1234.ts.net", true},
		{"gpubox.local", false},
		{"192.168.1.21", false},
		{"workstation2.local", false},
	} {
		if got := isLocalHost(tc.host, "workstation", addrs); got != tc.local {
			t.Errorf("%s: local %v, want %v", tc.host, got, tc.local)
		}
	}
	if !IsLocalURL("https://127.0.0.1:7743") || IsLocalURL("https://192.0.2.1:7743") || IsLocalURL("::not a url") {
		t.Fatal("IsLocalURL")
	}
}
