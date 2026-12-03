package coord

import (
	"context"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"takt.now/takt/internal/model"
)

// A reply without X-Takt-Version names no version: no "the coordinator
// runs , this is ..." warning, and the version a reply named before stays.
func TestReplyWithoutVersionHeaderWarnsOfNothing(t *testing.T) {
	dir, err := os.MkdirTemp("", "tkh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", SocketPath(dir))
	if err != nil {
		t.Skip("no unix socket here:", err)
	}
	var version atomic.Value
	version.Store("")
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if v := version.Load().(string); v != "" {
			w.Header().Set("X-Takt-Version", v)
		}
		_, _ = w.Write([]byte("{}"))
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })

	c := NewClient(dir)
	if line := c.noteVersion(""); line != "" {
		t.Errorf("no header, yet %q", line)
	}
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, seen := c.CoordinatorVersion(); seen {
		t.Errorf("no header, yet a version: %q", v)
	}
	version.Store("9.9.9")
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	version.Store("")
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.CoordinatorVersion(); v != "9.9.9" {
		t.Errorf("a reply without the header forgot the version: %q", v)
	}
	if line := c.noteVersion(model.BuildVersion); line != "" {
		t.Errorf("same version, yet %q", line)
	}
	if line := c.noteVersion("9.9.9"); line != "takt: the coordinator runs 9.9.9, this is "+model.BuildVersion {
		t.Errorf("another version: %q", line)
	}
}

// A process says the coordinator's other version once, however many calls
// it makes: a takt run makes several, and waits with more.
func TestSayVersionOnce(t *testing.T) {
	old := SaySkew
	t.Cleanup(func() { SaySkew = old })
	var said []string
	SaySkew = func(line string) { said = append(said, line) }
	for range 3 {
		SayVersionOnce("takt: the coordinator runs 7.7.7, this is x")
	}
	SayVersionOnce("takt: the coordinator runs 7.7.8, this is x")
	if len(said) != 2 || said[1] != "takt: the coordinator runs 7.7.8, this is x" {
		t.Errorf("said %q", said)
	}
}
