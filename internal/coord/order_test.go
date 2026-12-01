package coord

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// The dashboard keeps the order someone dragged the machines into on the
// coordinator: POST /api/machine-order, from this machine's dashboard only.
// Status says it as order and lists the machines in it, by group; GET
// /machines (takt machines) does too; a removed machine drops out of it.
func TestTheMachineOrderIsKeptOnTheCoordinator(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	for _, m := range []model.Machine{
		{Name: "flow", Online: true, Cores: 12},
		{Name: "mini", Online: true, Cores: 10},
		{Name: "zenbook", Online: false, OfflineSince: now},
		{Name: "nuc", AsleepSince: now},
		{Name: "win-job-vm", Online: true, EphemeralJob: "j1"},
	} {
		if err := c.store.UpsertMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	if local, ok, _ := c.store.GetMachine("local"); ok {
		local.Online, local.Readiness = true, nil // ready, whatever this machine lacks
		_ = c.store.UpsertMachine(local)
	}
	srv := httptest.NewServer(c.WebHandler())
	defer srv.Close()
	post := func(body string, header bool) (int, string) {
		req, _ := http.NewRequest("POST", srv.URL+"/api/machine-order", strings.NewReader(body))
		if header {
			req.Header.Set("X-Takt", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	statusNames := func() (string, string) {
		st, err := c.Status()
		if err != nil {
			t.Fatal(err)
		}
		var ns []string
		for _, m := range st.Machines {
			ns = append(ns, m.Name)
		}
		return strings.Join(ns, ","), strings.Join(st.Order, ",")
	}

	if got, order := statusNames(); got != "local,flow,mini,nuc,zenbook" || order != "" {
		t.Fatalf("before any order: %s (order %q)", got, order)
	}
	if code, _ := post(`{"names":["mini","flow"]}`, false); code != http.StatusForbidden {
		t.Fatalf("without the X-Takt header: %d", code)
	}
	if code, _ := post(`{"machine":"mini"}`, true); code != http.StatusBadRequest {
		t.Fatalf("without names: %d", code)
	}
	if code, _ := post(`{"names":["nobody"]}`, true); code != http.StatusConflict {
		t.Fatalf("only unknown names: %d", code)
	}
	// Unknown names, a job's own VM and a second mention are left out.
	code, body := post(`{"names":["zenbook","mini","ghost","win-job-vm","flow","mini"]}`, true)
	if code != 200 || body != `{"order":["zenbook","mini","flow"]}` {
		t.Fatalf("set order: %d %s", code, body)
	}
	if got, order := statusNames(); got != "mini,flow,local,nuc,zenbook" || order != "zenbook,mini,flow" {
		t.Fatalf("status after the order: %s (order %q)", got, order)
	}
	// The dashboard reads it from /api/status.
	resp, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Order []string `json:"order"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	if strings.Join(st.Order, ",") != "zenbook,mini,flow" {
		t.Fatalf("/api/status order %q", st.Order)
	}
	// takt machines lists them the same way.
	var ms []model.Machine
	mux := http.NewServeMux()
	c.addRoutes(mux, false)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/machines", nil))
	_ = json.Unmarshal(rec.Body.Bytes(), &ms)
	var got []string
	for _, m := range ms {
		if m.EphemeralJob == "" {
			got = append(got, m.Name)
		}
	}
	if strings.Join(got, ",") != "mini,flow,local,nuc,zenbook" {
		t.Fatalf("GET /machines: %v", got)
	}
	// mini goes offline: it moves to the last group, ahead of zenbook as
	// placed, and the others stay where they were.
	mini, _, _ := c.store.GetMachine("mini")
	mini.Online, mini.OfflineSince = false, now
	_ = c.store.UpsertMachine(mini)
	if got, _ := statusNames(); got != "flow,local,nuc,zenbook,mini" {
		t.Fatalf("after mini went offline: %s", got)
	}
	// A removed machine drops out of the order.
	if err := c.RemoveMachine("zenbook"); err != nil {
		t.Fatal(err)
	}
	if stored, _ := c.store.MachineOrder(); strings.Join(stored, ",") != "mini,flow" {
		t.Fatalf("stored order after removing zenbook: %v", stored)
	}
}
