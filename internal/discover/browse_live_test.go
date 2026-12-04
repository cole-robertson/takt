package discover

import (
	"context"
	"os"
	"testing"
	"time"
)

// liveExtra is what a platform adds to TestBrowseLive.
var liveExtra func(t *testing.T)

// TestBrowseLive advertises a coordinator here and finds it with Browse,
// as the installer's wizard does: on Windows through Windows' own DNS-SD,
// with no socket of the test's own listening for answers. It runs only
// when asked (TAKT_DISCOVER_LIVE=1, in a fresh VM through Takt), since it
// needs multicast on a real network interface.
func TestBrowseLive(t *testing.T) {
	if os.Getenv("TAKT_DISCOVER_LIVE") == "" {
		t.Skip("set TAKT_DISCOVER_LIVE=1 to browse this machine's network")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ad := Advert{Name: "takt-live-test", Port: 7743, TXT: map[string]string{"pin": "live"}}
	go func() {
		if err := Advertise(ctx, ad); err != nil {
			t.Logf("advertise: %v", err)
		}
	}()
	time.Sleep(500 * time.Millisecond)
	if liveExtra != nil {
		liveExtra(t)
	}
	found, err := Browse(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("found: %+v", found)
	for _, f := range found {
		if f.Name == ad.Name && f.Port == ad.Port && len(f.Addrs) > 0 {
			return
		}
	}
	t.Fatalf("didn't find %s", ad.Name)
}
