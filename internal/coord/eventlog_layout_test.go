package coord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestDashboardEventLogOpenWhileNew: in a fleet that has run only a few jobs,
// the event log starts open on All, so whoever set it up sees where their
// first jobs ran without opening it. Once they close it, it stays closed. A
// fleet with a history starts with it closed, on Failed, as before.
func TestDashboardEventLogOpenWhileNew(t *testing.T) {
	chromeBin := chromium(t)
	c, _ := oneMachineFleet(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/log-check", func(w http.ResponseWriter, r *http.Request) {
		html := `<!doctype html><html><body style="margin:0">
<iframe id="a" src="/?nosse=1" style="width:1280px;height:900px;border:0"></iframe>
<iframe id="b" src="/?nosse=1" style="width:390px;height:900px;border:0"></iframe><script>
const done = (res) => { const el = document.createElement('pre'); el.id = 'log-result'; el.textContent = JSON.stringify(res); document.body.appendChild(el); };
let loaded = 0;
['a', 'b'].forEach(id => document.getElementById(id).addEventListener('load', () => { if (++loaded === 2) setTimeout(() => run().catch(e => done({ error: String(e && e.stack || e) })), 450); }));
const jobs = (n) => Array.from({ length: n }, (_, i) => ({ id: 'j' + i, kind: 'hello ' + i, machine: 'build-box', state: 'done', priority: 1,
  needs: { cores: 1, mem_mb: 512 }, created_at: new Date(Date.now() - i * 60000).toISOString(), ended_at: new Date(Date.now() - i * 60000).toISOString() }));
const tick = () => new Promise(r => setTimeout(r, 30));
async function run() {
  const st = await (await fetch('/api/status')).json();
  const look = (fw) => { const fd = fw.document; return {
    open: fd.getElementById('log-panel').open,
    filter: fd.querySelector('#log-filters .f-btn.active').getAttribute('data-state'),
    rows: fd.querySelectorAll('#log-list .log-row').length,
  }; };
  const a = document.getElementById('a').contentWindow, b = document.getElementById('b').contentWindow;
  const res = { empty: look(a) };
  a.render(Object.assign({}, st, { recent: jobs(4) }));
  await tick();
  res.fewJobs = look(a);
  a.document.getElementById('log-panel').open = false; // the person closes it
  await tick();
  a.render(Object.assign({}, st, { recent: jobs(5) }));
  await tick();
  res.closedByPerson = look(a);
  b.render(Object.assign({}, st, { recent: jobs(25) }));
  await tick();
  res.history = look(b);
  done(res);
}
</script></body></html>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	})
	mux.Handle("/", c.WebHandler())
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	out, err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--window-size=1700,1000",
		"--virtual-time-budget=3000", "--dump-dom", ts.URL+"/log-check").Output()
	cancel()
	if err != nil {
		t.Fatalf("chromium: %v", err)
	}
	dom := string(out)
	i := strings.Index(dom, `<pre id="log-result">`)
	if i < 0 {
		t.Fatal("no result")
	}
	rest := dom[i+len(`<pre id="log-result">`):]
	if j := strings.Index(rest, `</pre>`); j >= 0 {
		rest = rest[:j]
	}
	type look struct {
		Open   bool
		Filter string
		Rows   int
	}
	var r struct {
		Error                                   string
		Empty, FewJobs, ClosedByPerson, History look
	}
	if err := json.Unmarshal([]byte(strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">").Replace(rest)), &r); err != nil {
		t.Fatalf("%v in %q", err, rest)
	}
	if r.Error != "" {
		t.Fatalf("the harness failed: %s", r.Error)
	}
	if r.Empty.Open {
		t.Errorf("no job yet, yet the event log is open: %+v", r.Empty)
	}
	if want := (look{Open: true, Filter: "all", Rows: 4}); r.FewJobs != want {
		t.Errorf("a new fleet's first jobs: %+v, want %+v", r.FewJobs, want)
	}
	if r.ClosedByPerson.Open {
		t.Errorf("closed by the person, yet open again: %+v", r.ClosedByPerson)
	}
	if want := (look{Open: false, Filter: "failed", Rows: 0}); r.History != want {
		t.Errorf("a fleet with a history: %+v, want %+v", r.History, want)
	}
}
