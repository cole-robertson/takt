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

// Records as Windows' DNS-SD hands them over (no wire format, a host
// name in another case) make the same coordinator; an instance heard of
// only by its PTR still shows, for its host to be asked separately.
func TestAssembleRecords(t *testing.T) {
	recs := []rrec{
		{name: Service, typ: typePTR, target: "tower." + Service},
		{name: "tower." + Service, typ: typeSRV, port: 7743, target: "Tower-takt.local."},
		{name: "tower." + Service, typ: typeTXT, txt: []string{"pin=abc", "version=0.1.0", "junk"}},
		{name: "tower-takt.local.", typ: typeA, ip: "192.168.1.5"},
		{name: "tower-takt.local.", typ: typeA, ip: "192.168.1.5"},
		{name: Service, typ: typePTR, target: "mini." + Service},
		{name: "other._ssh._tcp.local.", typ: typeSRV, port: 22, target: "x.local."},
	}
	got := assemble(recs)
	want := []Found{
		{Name: "mini", TXT: map[string]string{}},
		{Name: "tower", Port: 7743, Addrs: []string{"192.168.1.5"}, TXT: map[string]string{"pin": "abc", "version": "0.1.0"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if hostFor("my.box") != "my-box-takt.local." {
		t.Fatal(hostFor("my.box"))
	}
}
