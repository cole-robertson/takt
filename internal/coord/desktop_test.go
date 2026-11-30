package coord

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// Desktop mode is on for a laptop nobody set, can be turned off and on from
// the dashboard and by a machine for itself over HTTPS (never for another;
// remoteFleet's joined machine is "gpubox"), survives a fresh probe, and
// shows in status with what it keeps.
func TestDesktopModeFromTheDashboardAndFromTheMachineItself(t *testing.T) {
	c, cfg := remoteFleet(t)
	_ = c.store.UpsertMachine(model.Machine{Name: "gpubox", Link: true, Online: true, Cores: 12, MemTotalMB: 32768})
	_ = c.store.UpsertMachine(model.Machine{Name: "laptop", Link: true, Online: true, Cores: 24, MemTotalMB: 32768, Laptop: true})

	desk := func() map[string]model.MachineStatus {
		st, _ := c.Status()
		out := map[string]model.MachineStatus{}
		for _, m := range st.Machines {
			out[m.Name] = m
		}
		return out
	}
	if d := desk(); !d["laptop"].DesktopOn || d["laptop"].DesktopCores != 2 || d["laptop"].DesktopMemMB != 4096 || d["gpubox"].DesktopOn {
		t.Fatalf("defaults: laptop %+v, gpubox on %v", d["laptop"].DesktopOn, d["gpubox"].DesktopOn)
	}

	srv := httptest.NewServer(c.WebHandler())
	defer srv.Close()
	post := func(body string, header bool) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/desktop", strings.NewReader(body))
		if header {
			req.Header.Set("X-Takt", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(`{"machine":"laptop","on":false}`, false); code != http.StatusForbidden {
		t.Fatalf("Desktop mode without the dashboard's header: %d", code)
	}
	if code := post(`{"machine":"laptop","on":false}`, true); code != 200 {
		t.Fatalf("dashboard Desktop off: %d", code)
	}
	if m, _, _ := c.store.GetMachine("laptop"); m.DesktopMode() || m.Desktop == nil {
		t.Fatal("turning Desktop mode off on a laptop didn't stick")
	}
	// A fresh probe says it is a laptop again; the setting stays.
	updated := model.Machine{Name: "laptop", Link: true, Online: true, Cores: 24, Laptop: true}
	cur, _, _ := c.store.GetMachine("laptop")
	keepCoordinatorFields(&updated, cur)
	if updated.DesktopMode() {
		t.Fatal("a probe turned Desktop mode back on")
	}

	cl := NewRemoteClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cl.SetDesktop(ctx, "gpubox", true); err != nil {
		t.Fatalf("gpubox turning on its own Desktop mode: %v", err)
	}
	if m, _, _ := c.store.GetMachine("gpubox"); !m.DesktopMode() {
		t.Fatal("gpubox's own Desktop mode didn't stick")
	}
	if err := cl.SetDesktop(ctx, "laptop", true); err == nil || !strings.Contains(err.Error(), "only its own") {
		t.Fatalf("gpubox turning on the laptop's Desktop mode: %v", err)
	}
	if d := desk(); d["laptop"].DesktopOn || !d["gpubox"].DesktopOn || d["gpubox"].DesktopCores != 2 {
		t.Fatalf("after the changes: laptop %v, gpubox %v (%d cores)", d["laptop"].DesktopOn, d["gpubox"].DesktopOn, d["gpubox"].DesktopCores)
	}
}
