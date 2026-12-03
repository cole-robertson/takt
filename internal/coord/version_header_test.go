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
