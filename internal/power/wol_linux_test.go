package power

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Only a physical wired card counts: Wi-Fi, a bridge and Docker's veth
// have a radio or no device behind them.
func TestWiredInterfacesArePhysicalEthernet(t *testing.T) {
	root := t.TempDir()
	mk := func(name, typ string, device bool, extra ...string) {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "type"), []byte(typ+"\n"), 0o644)
		if device {
			_ = os.MkdirAll(filepath.Join(dir, "device"), 0o755)
		}
		for _, e := range extra {
			_ = os.MkdirAll(filepath.Join(dir, e), 0o755)
		}
	}
	mk("lo", "772", false)
	mk("enp5s0", "1", true)
	mk("wlan0", "1", true, "wireless")
	mk("wlp2s0", "1", true, "phy80211")
	mk("docker0", "1", false)
	mk("tailscale0", "65534", false)
	if got := wiredIn(root); !slices.Equal(got, []string{"enp5s0"}) {
		t.Fatalf("got %v", got)
	}
}
