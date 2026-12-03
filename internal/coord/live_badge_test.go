package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// oneMachineFleet is a fleet that just started: the coordinator's machine and
// nothing else, no job yet.
func oneMachineFleet(t *testing.T) (*Coordinator, *httptest.Server) {
	t.Helper()
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.store.UpsertMachine(model.Machine{
		Name: "build-box", Hostname: "build-box", Coordinator: true, OS: "linux", Arch: "amd64", Online: true, LastProbeAt: time.Now(),
		Cores: 16, CPUUsePct: 6, Load1: 0.4, MemTotalMB: 32768, MemAvailMB: 27000, FreeDiskGB: 300, Features: []string{"linux", "amd64", "docker"},
		Docker: &model.DockerEngine{Platform: "linux/amd64", CPUs: 16, MemMB: 32768, Compose: true},
	})
	mux := http.NewServeMux()
	mux.Handle("/", c.WebHandler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return c, ts
}

// chromium is the headless Chromium the layout tests drive, or a skip.
func chromium(t *testing.T) string {
	t.Helper()
	for _, b := range []string{"chromium", "google-chrome", "chromium-browser"} {
		if p, err := exec.LookPath(b); err == nil {
			return p
		}
	}
	t.Skip("headless chromium not installed")
	return ""
}

// TestDashboardLiveBadge: the header's badge says "connecting", grey, until
// the first event, and turns red only once a connection that worked is lost.
// A stream left open holds headless Chromium's virtual time, so "live" after
// the first status is checked by TestDashboardFirstRun.
func TestDashboardLiveBadge(t *testing.T) {
	chromeBin := chromium(t)
	c, _ := oneMachineFleet(t)
	badge := func(events http.HandlerFunc) string {
		t.Helper()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /events", events)
		mux.Handle("/", c.WebHandler())
		ts := httptest.NewServer(mux)
		defer ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--virtual-time-budget=1500", "--dump-dom", ts.URL+"/?theme=light").Output()
		if err != nil {
			t.Fatalf("chromium: %v", err)
		}
		dom := string(out)
		part := func(id string) string {
			i := strings.Index(dom, `id="`+id+`"`)
			if i < 0 {
				return "missing"
			}
			rest := dom[i:]
			if j := strings.Index(rest, "</span>"); j >= 0 {
				rest = rest[:j]
			}
			return rest
		}
		return part("live-dot") + " | " + part("live-txt")
	}
	// No event stream: it never connected, so it isn't red.
	never := badge(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	if !strings.Contains(never, `class="live-dot wait"`) || !strings.HasSuffix(never, ">connecting") {
		t.Errorf("a dashboard that never connected shows %q, want a grey \"connecting\"", never)
	}
	status := func() []byte {
		st, _ := c.Status()
		b, _ := json.Marshal(st)
		return b
	}
	// One event, then the stream closes: live, then lost.
	lost := badge(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "retry: 60000\ndata: %s\n\n", status())
	})
	if !strings.Contains(lost, `class="live-dot off"`) || !strings.HasSuffix(lost, ">reconnecting") {
		t.Errorf("a dashboard whose stream closed shows %q, want a red \"reconnecting\"", lost)
	}
}
