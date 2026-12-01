package discover

import (
	"net"
	"reflect"
	"testing"
)

// A browser's query is recognized, and the answer it gets back names the
// coordinator, its port, its addresses and its TXT keys.
func TestAnswerRoundTrip(t *testing.T) {
	if !asksFor(query(Service), Service) || asksFor(query("_other._tcp.local."), Service) {
		t.Fatal("query not recognized")
	}
	ad := Advert{Name: "tower", Port: 7743, TXT: map[string]string{"pin": "sha256//abc=", "version": "0.1.0"}}
	got := parseAnswer(answer(ad, []net.IP{net.IPv4(192, 168, 1, 5)}))
	want := []Found{{Name: "tower", Port: 7743, Addrs: []string{"192.168.1.5"}, TXT: ad.TXT}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if parseAnswer(query(Service)) != nil {
		t.Fatal("a query read as an answer")
	}
}
