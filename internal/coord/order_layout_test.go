package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// TestDashboardOrdersMachines drives the dashboard's machine order in
// headless Chromium, in both views and themes, at a phone's and a desktop's
// width: machines come by group (ready, getting ready, asleep, not used,
// offline), then in the order set; dragging a machine's header (a row in the
// compact view) with a mouse, or a finger held still, moves it within its
// group, shows where it lands and saves the order on the coordinator;
// Alt+Up moves the focused one; a swipe doesn't move anything; a live
// update keeps the order without touching the lanes; and a machine that
// goes offline moves to the last group. TestDashboardMobileNoHorizontalOverflow
// checks the same dashboard for overflow at every width.
//
// With TAKT_DASHBOARD_SHOTS set it also saves screenshots mid-drag.
func TestDashboardOrdersMachines(t *testing.T) {
	chromeBin := ""
	for _, b := range []string{"chromium", "google-chrome", "chromium-browser"} {
		if p, err := exec.LookPath(b); err == nil {
			chromeBin = p
			break
		}
	}
	if chromeBin == "" {
		t.Skip("headless chromium not installed")
	}
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	if local, ok, _ := c.store.GetMachine("local"); ok {
		local.Hostname, local.Online, local.Readiness, local.Cores, local.MemTotalMB, local.MemAvailMB = "tower", true, nil, 8, 16384, 12000
		_ = c.store.UpsertMachine(local)
	}
	for _, m := range []model.Machine{
		{Name: "flow", OS: "linux", Link: true, Online: true, Cores: 12, MemTotalMB: 32768, MemAvailMB: 30000},
		{Name: "mini", OS: "darwin", Link: true, Online: true, Cores: 10, MemTotalMB: 16384, MemAvailMB: 12000},
		{Name: "studio", OS: "darwin", Link: true, Online: true, Cores: 12, MemTotalMB: 32768, MemAvailMB: 28000,
			Readiness: []model.ReadyItem{{What: "macOS image", Detail: "downloading 45% of 27.1 GB", Percent: 45, Blocking: true}}},
		{Name: "nuc", OS: "linux", Link: true, Cores: 4, MemTotalMB: 16000, AsleepSince: now.Add(-20 * time.Minute)},
		{Name: "thinkpad", OS: "linux", Link: true, Online: true, Cores: 16, MemTotalMB: 32768, MemAvailMB: 20000, PausedSince: now.Add(-25 * time.Minute)},
		{Name: "builder", OS: "darwin", Link: true, Cores: 10, MemTotalMB: 16384, OfflineSince: now.Add(-50 * time.Minute)},
	} {
		_ = c.store.UpsertMachine(m)
	}

	// The harness: the dashboard in an iframe of the asked width. With
	// shot=1 it stops mid-drag for a screenshot; otherwise it runs every
	// step and writes what it saw into the page.
	mux := http.NewServeMux()
	mux.HandleFunc("/order-check", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		src := fmt.Sprintf("/?theme=%s&view=%s&nosse=1", q.Get("theme"), q.Get("view"))
		html := fmt.Sprintf(`<!doctype html><html><body style="margin:0"><iframe id="f" src="%s" style="width:%spx;height:%spx;border:0"></iframe><script>
const SHOT = %q === '1';
const done = (res) => {
  const el = document.createElement('pre');
  el.id = 'order-result';
  el.textContent = JSON.stringify(res);
  document.body.appendChild(el);
};
document.getElementById('f').addEventListener('load', () => setTimeout(() => run().catch(e => done({ error: String(e && e.stack || e) })), 450));
async function run() {
  const fw = document.getElementById('f').contentWindow, fd = fw.document;
  const compact = fd.documentElement.getAttribute('data-view') === 'compact';
  const items = () => compact ? [...fd.querySelectorAll('#compact .c-mrow[data-machine], #compact .c-away-item[data-machine]')] : [...fd.querySelectorAll('#lanes > .lane[data-machine]')];
  const order = () => items().map(e => e.dataset.machine).join(',');
  const item = (n) => items().find(e => e.dataset.machine === n);
  const handle = (n) => item(n).querySelector(compact ? '.c-name, strong' : '.lane-name');
  const focusable = (n) => compact ? item(n) : item(n).querySelector('.lane-head');
  const sleep = (ms) => new Promise(r => setTimeout(r, ms));
  const posts = [];
  const realFetch = fw.fetch.bind(fw);
  fw.fetch = (url, opts) => { if (url === '/api/machine-order') posts.push(JSON.parse(opts.body).names.join(',')); return realFetch(url, opts); };
  const pe = (type, el, x, y, kind) => el.dispatchEvent(new fw.PointerEvent(type, { bubbles: true, cancelable: true, pointerId: kind === 'touch' ? 7 : 1, pointerType: kind || 'mouse', isPrimary: true, button: type === 'pointermove' ? -1 : 0, buttons: type === 'pointerup' ? 0 : 1, clientX: x, clientY: y }));
  const center = (el) => { const r = el.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; };
  // Drag name's handle to just inside target's top and say what showed mid-drag.
  async function dragTo(name, target, kind, release) {
    const h = handle(name);
    const [x, y] = center(h);
    pe('pointerdown', h, x, y, kind);
    if (kind === 'touch') await sleep(350);
    const tr = item(target).getBoundingClientRect();
    const ty = tr.top + 4;
    for (let i = 1; i <= 6; i++) pe('pointermove', h, x, y + (ty - y) * i / 6, kind);
    const ind = fd.getElementById('drop-ind'), ir = ind.getBoundingClientRect();
    const mid = { shown: ind.classList.contains('on') && ir.width > 20 && ir.height >= 2 && ir.height <= 4,
      near: Math.abs((ir.top + ir.bottom) / 2 - tr.top) < 14, faded: item(name).classList.contains('m-drag-src') };
    if (release === false) return mid;
    pe('pointerup', h, x, ty, kind);
    await sleep(150);
    return mid;
  }
  if (SHOT) { await dragTo('mini', 'local', 'mouse', false); return; }
  const res = { start: order() };
  res.drag = await dragTo('mini', 'local');
  res.afterDrag = order(); res.posted = posts.slice();
  // thinkpad is alone in its group: dragging it to the top lands nowhere.
  res.crossDrag = await dragTo('thinkpad', 'local');
  res.afterCross = order(); res.postsAfterCross = posts.length;
  // Alt+Up on the focused flow.
  focusable('flow').focus();
  focusable('flow').dispatchEvent(new fw.KeyboardEvent('keydown', { key: 'ArrowUp', altKey: true, bubbles: true, cancelable: true }));
  await sleep(150);
  res.afterKey = order();
  res.keyFocus = fd.activeElement === focusable('flow');
  // A finger held still drags; a swipe scrolls and moves nothing.
  res.touch = await dragTo('local', 'mini', 'touch');
  res.afterTouch = order();
  const posted = posts.length;
  const sh = handle('studio'), [sx, sy] = center(sh);
  pe('pointerdown', sh, sx, sy, 'touch'); pe('pointermove', sh, sx, sy - 40, 'touch'); pe('pointerup', sh, sx, sy - 40, 'touch');
  await sleep(350);
  res.swipeMoved = posts.length !== posted || order() !== res.afterTouch || !!fd.querySelector('.m-drag-src');
  // A live update from the coordinator keeps the order, and the lanes stay put.
  const st = await (await realFetch('/api/status')).json();
  res.serverOrder = (st.order || []).join(',');
  const before = new Map(items().map(e => [e.dataset.machine, e]));
  let moves = 0;
  const mo = new fw.MutationObserver(ms => ms.forEach(m => { if (m.type === 'childList' && m.target.id === 'lanes') moves++; }));
  mo.observe(fd.getElementById('lanes'), { childList: true });
  fw.render(st);
  fw.render(JSON.parse(JSON.stringify(st)));
  await sleep(20);
  mo.disconnect();
  res.afterLive = order();
  res.laneMoves = moves;
  res.sameNodes = compact || items().every(e => before.get(e.dataset.machine) === e);
  // flow goes offline: it moves to the last group, the others stay.
  const off = JSON.parse(JSON.stringify(st));
  off.machines.forEach(m => { if (m.name === 'flow') { m.online = false; m.state = 'offline'; m.offline_since = new Date().toISOString(); } });
  fw.render(off);
  await sleep(20);
  res.afterOffline = order();
  done(res);
}
</script></body></html>`, src, q.Get("w"), q.Get("h"), q.Get("shot"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	})
	mux.Handle("/", c.WebHandler())
	mts := httptest.NewServer(mux)
	defer mts.Close()

	type midDrag struct{ Shown, Near, Faded bool }
	type result struct {
		Error                                                                                    string
		Start, AfterDrag, AfterCross, AfterKey, AfterTouch, AfterLive, AfterOffline, ServerOrder string
		Posted                                                                                   []string
		PostsAfterCross, LaneMoves                                                               int
		Drag, CrossDrag, Touch                                                                   midDrag
		KeyFocus, SwipeMoved, SameNodes                                                          bool
	}
	for _, view := range []string{"full", "compact"} {
		for _, width := range []int{360, 1280} {
			for _, theme := range []string{"light", "dark"} {
				at := fmt.Sprintf("%s view at %dpx (%s)", view, width, theme)
				if err := c.store.SetMachineOrder(nil); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				out, err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--window-size=1440,1000",
					"--virtual-time-budget=4000", "--dump-dom",
					fmt.Sprintf("%s/order-check?w=%d&h=1400&theme=%s&view=%s", mts.URL, width, theme, view)).Output()
				cancel()
				if err != nil {
					t.Fatalf("%s: chromium: %v", at, err)
				}
				dom := string(out)
				i := strings.Index(dom, `<pre id="order-result">`)
				if i < 0 {
					t.Fatalf("%s: no result", at)
				}
				rest := dom[i+len(`<pre id="order-result">`):]
				if j := strings.Index(rest, `</pre>`); j >= 0 {
					rest = rest[:j]
				}
				var r result
				if err := json.Unmarshal([]byte(strings.ReplaceAll(strings.ReplaceAll(rest, "&amp;", "&"), "&lt;", "<")), &r); err != nil {
					t.Fatalf("%s: %v in %q", at, err, rest)
				}
				if r.Error != "" {
					t.Fatalf("%s: the harness failed: %s", at, r.Error)
				}
				// The compact view lists the online machines' rows, then the
				// line of away ones (asleep, offline), each in this order.
				want := func(full, compact string) string {
					if view == "compact" {
						return compact
					}
					return full
				}
				check := func(ok bool, format string, args ...any) {
					t.Helper()
					if !ok {
						t.Errorf("%s: "+format, append([]any{at}, args...)...)
					}
				}
				check(r.Start == want("local,flow,mini,studio,nuc,thinkpad,builder", "local,flow,mini,studio,thinkpad,nuc,builder"), "start order %s", r.Start)
				check(r.Drag.Shown && r.Drag.Near && r.Drag.Faded, "mid-drag: indicator shown %v, at the drop %v, dragged machine faded %v", r.Drag.Shown, r.Drag.Near, r.Drag.Faded)
				check(r.AfterDrag == want("mini,local,flow,studio,nuc,thinkpad,builder", "mini,local,flow,studio,thinkpad,nuc,builder"), "after dragging mini to the top: %s", r.AfterDrag)
				check(len(r.Posted) == 1 && r.Posted[0] == "mini,local,flow,studio,nuc,thinkpad,builder", "posted %q", r.Posted)
				check(!r.CrossDrag.Shown && r.AfterCross == r.AfterDrag && r.PostsAfterCross == 1, "dragging thinkpad out of its group: indicator %v, order %s, %d posts", r.CrossDrag.Shown, r.AfterCross, r.PostsAfterCross)
				check(r.AfterKey == want("mini,flow,local,studio,nuc,thinkpad,builder", "mini,flow,local,studio,thinkpad,nuc,builder") && r.KeyFocus, "Alt+Up on flow: %s, focus kept %v", r.AfterKey, r.KeyFocus)
				check(r.Touch.Shown && r.Touch.Faded && r.AfterTouch == want("local,mini,flow,studio,nuc,thinkpad,builder", "local,mini,flow,studio,thinkpad,nuc,builder"), "touch drag: mid %+v, order %s", r.Touch, r.AfterTouch)
				check(!r.SwipeMoved, "a swipe moved a machine")
				check(r.ServerOrder == "local,mini,flow,studio,nuc,thinkpad,builder", "the coordinator keeps %s", r.ServerOrder)
				check(r.AfterLive == r.AfterTouch && r.LaneMoves == 0 && r.SameNodes, "live update: order %s, %d lane moves, same lanes %v", r.AfterLive, r.LaneMoves, r.SameNodes)
				check(r.AfterOffline == want("local,mini,studio,nuc,thinkpad,flow,builder", "local,mini,studio,thinkpad,nuc,flow,builder"), "after flow went offline: %s", r.AfterOffline)
			}
		}
	}
	if dir := os.Getenv("TAKT_DASHBOARD_SHOTS"); dir != "" {
		for _, view := range []string{"full", "compact"} {
			for _, s := range []struct {
				name, theme string
				w, h        int
			}{{"desktop-light", "light", 1280, 1100}, {"phone-dark", "dark", 390, 1500}} {
				_ = c.store.SetMachineOrder(nil)
				path := filepath.Join(dir, "order-drag-"+view+"-"+s.name+".png")
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--hide-scrollbars",
					fmt.Sprintf("--window-size=%d,%d", s.w, s.h), "--virtual-time-budget=2500", "--screenshot="+path,
					fmt.Sprintf("%s/order-check?w=%d&h=%d&theme=%s&view=%s&shot=1", mts.URL, s.w, s.h, s.theme, view)).Run()
				cancel()
				if err != nil {
					t.Fatalf("screenshot %s: %v", path, err)
				}
				t.Logf("screenshot %s", path)
			}
		}
	}
}
