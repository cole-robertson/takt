package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"takt.now/takt/internal/model"
	"testing"
	"time"
)

func TestCommandPowerPermissionsAndPrivacy(t *testing.T) {
	c, _, _ := powerCoord(t)
	m := model.Machine{Name: "burst", OS: "linux"}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		remote, denied bool
		want           int
	}{{true, false, 403}, {false, true, 403}, {false, false, 200}} {
		mux := http.NewServeMux()
		c.addRoutes(mux, test.remote)
		r := httptest.NewRequest("POST", "/machines/burst/power-commands", strings.NewReader(`{"wake":"synthetic-start","sleep":"synthetic-stop"}`))
		if test.denied {
			r = r.WithContext(context.WithValue(r.Context(), powerAdminKey{}, false))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != test.want {
			t.Fatalf("%+v: %s", test, w.Body)
		}
	}
	cur, _, err := c.store.GetMachine(m.Name)
	if err != nil || !cur.CommandPower || !cur.AutoSleep {
		t.Fatalf("missing power policy %+v %v", cur, err)
	}
	if err := c.store.UpsertMachine(cur); err != nil {
		t.Fatal(err)
	}
	up, down, err := c.store.PowerCommands(m.Name)
	if err != nil || up != "synthetic-start" || down != "synthetic-stop" {
		t.Fatalf("probe dropped commands: %v", err)
	}
	st, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "synthetic-") {
		t.Fatal("command visible in status")
	}
	if err := c.setPowerCommands(m.Name, powerCommands{Wake: "only"}); err == nil {
		t.Fatal("accepted incomplete pair")
	}
	if err := c.setPowerCommands(m.Name, powerCommands{}); err != nil {
		t.Fatal(err)
	}
	cur, _, _ = c.store.GetMachine(m.Name)
	if cur.CommandPower || cur.AutoSleep {
		t.Fatal("failed to clear power policy")
	}
}

func TestCommandPowerWakesOnceAndSleepsJoinedWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell fixtures")
	}
	c, _, _ := powerCoord(t)
	serveLink(t, c)
	_, token, err := c.joinLine(JoinOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.probeFn = idleProbe
	m := model.Machine{Name: "burst", OS: "linux", Cores: 8, MemTotalMB: 16000, MemAvailMB: 15000}
	if err := c.store.UpsertMachine(m); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "commands")
	pair := powerCommands{fmt.Sprintf("echo start:$TAKT_MACHINE >> %q", log), fmt.Sprintf("echo stop:$TAKT_MACHINE >> %q", log)}
	if err := c.setPowerCommands(m.Name, pair); err != nil {
		t.Fatal(err)
	}
	c.sleepFn = nil
	c.wakeFn = nil
	j, err := c.Submit(model.Job{Command: "echo ok", Detached: true, Needs: model.Needs{Cores: 1, MemMB: 256}})
	if err != nil {
		t.Fatal(err)
	}
	c.scheduleTick()
	c.scheduleTick()
	waitFor(t, "overflow start", 5*time.Second, func() bool { b, _ := os.ReadFile(log); return string(b) == "start:burst\n" })
	if _, err := c.Wake(context.Background(), m.Name); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("concurrent wake: %v", err)
	}
	joinWith(t, c, m.Name, token)
	waitFor(t, "wake completion", 5*time.Second, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.powerBusy[m.Name] })
	waitFor(t, "online", 5*time.Second, func() bool { cur, _, _ := c.store.GetMachine(m.Name); return cur.Online })
	if err := c.Cancel(j.ID, "finished fixture"); err != nil {
		t.Fatal(err)
	}
	if err := c.Sleep(m.Name); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); string(b) != "start:burst\nstop:burst\n" {
		t.Fatalf("power calls %q", b)
	}
}
