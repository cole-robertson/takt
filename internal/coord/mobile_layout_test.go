package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

func TestDashboardMobileNoHorizontalOverflow(t *testing.T) {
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

	// Seed realistic fleet + telemetry + running/queued/recent jobs so mobile layout is fully exercised.
	flow := model.Machine{
		Name: "flow", Hostname: "flow", SSHHost: "flow.local", OS: "linux", Arch: "amd64",
		Cores: 12, CPUUsePct: 42, Load1: 5.4, MemTotalMB: 32768, MemAvailMB: 24000, FreeDiskGB: 400, Online: true,
		GPUs: []model.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 3090", MemMB: 24576, MemUsedMB: 1200, UtilPct: 35, TempC: 52}},
		Telemetry: &model.MachineTelemetry{
			CPUUserPct: 34, CPUSysPct: 8, PerCorePct: []float64{50, 40, 30, 60, 20, 80, 10, 45, 55, 25, 35, 70},
			Load1: 5.4, Load5: 4.1, Load15: 3.2, UptimeSec: 18400, MemAppsMB: 7200, MemCachedMB: 4100,
			SwapTotalMB: 8192, SwapUsedMB: 1024, DiskTotalGB: 1000, DiskReadBPS: 2048000, DiskWriteBPS: 1024000,
			NetRxBPS: 512000, NetTxBPS: 128000,
			Sensors: []model.SensorReading{{Name: "CPU Tctl", Kind: "temp", Value: 64.5, Unit: "°C"}},
			TopCPU:  []model.ProcStat{{Name: "ruby", Count: 12, CPUPct: 28.4, MemMB: 4200}},
		},
	}
	_ = c.store.UpsertMachine(flow)
	c.recordTelemetry(flow)

	now := time.Now()
	_ = c.store.SaveJob(model.Job{
		ID: "20261129-033000-run1", Project: "chatwithwork", Kind: "Chat with Work: system tests, shard 1/2",
		Command:     "script/takt-ci shard-system 0 2 --extra-very-long-command-argument-that-must-not-overflow-viewport",
		RequestedBy: "Claude Code (w1:pBV)", WorkDir: "/home/carmine/Work/chatwithwork",
		Priority: model.PriorityShip, State: model.StateRunning, Machine: "local",
		Needs: model.Needs{Cores: 4, MemMB: 8192, Features: []string{"browser"}}, CreatedAt: now.Add(-2 * time.Minute), StartedAt: now.Add(-2 * time.Minute),
	})
	_ = c.store.SaveJob(model.Job{
		ID: "20261129-033000-q1", Project: "chatwithwork", Kind: "Chat with Work: unit tests, shard 2/2",
		Command: "script/takt-ci shard-unit 1 2", RequestedBy: "Antigravity", Priority: model.PriorityCheck,
		State: model.StateQueued, Needs: model.Needs{Cores: 4, MemMB: 4096}, CreatedAt: now.Add(-30 * time.Second),
	})
	_ = c.store.SaveJob(model.Job{
		ID: "20261129-033000-done1", Project: "chatwithwork", Kind: "Chat with Work: lint & security",
		Command: "script/takt-ci lint --very-long-flag-value-to-test-truncation", RequestedBy: "Codex",
		Priority: model.PriorityCheck, State: model.StateDone, Machine: "flow", PeakMemMB: 2800, AvgCPUCores: 3.4,
		Needs: model.Needs{Cores: 4, MemMB: 4096}, CreatedAt: now.Add(-5 * time.Minute), StartedAt: now.Add(-5 * time.Minute), EndedAt: now.Add(-1 * time.Minute),
	})

	ts := httptest.NewServer(c.WebHandler())
	defer ts.Close()

	// Measure scrollWidth vs innerWidth using chromium --dump-dom after inline script stamps data-overflow-check.
	// We serve a tiny wrapper page on a second test server that embeds or evaluates the dashboard,
	// OR inject a measurement helper via a dedicated /test-measure endpoint? Even simpler: serve dashboard HTML
	// with a tiny measurement script appended in this test handler!
	mux := http.NewServeMux()
	mux.HandleFunc("/measure", func(w http.ResponseWriter, r *http.Request) {
		width := r.URL.Query().Get("w")
		if width == "" {
			width = "390"
		}
		theme := r.URL.Query().Get("theme")
		src := fmt.Sprintf("/?theme=%s&expand=local,flow&log=open&nosse=1", theme)
		html := fmt.Sprintf(`<!doctype html><html><body style="margin:0"><iframe id="f" src="%s" style="width:%spx;height:900px;border:0"></iframe><script>
document.getElementById('f').addEventListener('load', () => {
  setTimeout(() => {
    const fw = document.getElementById('f').contentWindow;
    const fd = fw.document;
    const res = { innerWidth: fw.innerWidth, scrollWidth: fd.documentElement.scrollWidth };
    const el = document.createElement('pre');
    el.id = 'overflow-result';
    el.textContent = JSON.stringify(res);
    document.body.appendChild(el);
  }, 450);
});
</script></body></html>`, src, width)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	})
	mux.Handle("/", c.WebHandler())
	mts := httptest.NewServer(mux)
	defer mts.Close()

	for _, width := range []int{360, 390, 412, 768} {
		for _, theme := range []string{"light", "dark"} {
			url := fmt.Sprintf("%s/measure?w=%d&theme=%s", mts.URL, width, theme)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			out, err := exec.CommandContext(ctx, chromeBin,
				"--headless=new", "--disable-gpu",
				"--window-size=1024,1000",
				"--virtual-time-budget=1200",
				"--dump-dom", url,
			).Output()
			cancel()
			if err != nil {
				t.Fatalf("chromium %dpx %s failed: %v", width, theme, err)
			}
			dom := string(out)
			start := strings.Index(dom, `<pre id="overflow-result">`)
			if start < 0 {
				t.Fatalf("missing overflow-result at %dpx %s", width, theme)
			}
			rest := dom[start+len(`<pre id="overflow-result">`):]
			end := strings.Index(rest, `</pre>`)
			if end < 0 {
				t.Fatalf("unterminated overflow-result at %dpx %s", width, theme)
			}
			var m struct {
				InnerWidth  int `json:"innerWidth"`
				ScrollWidth int `json:"scrollWidth"`
			}
			if err := json.Unmarshal([]byte(rest[:end]), &m); err != nil {
				t.Fatalf("parse overflow-result %q: %v", rest[:end], err)
			}
			if m.InnerWidth != width {
				t.Fatalf("expected iframe innerWidth=%d, got %d", width, m.InnerWidth)
			}
			if m.ScrollWidth > m.InnerWidth {
				t.Errorf("horizontal overflow at %dpx (%s): scrollWidth=%d > innerWidth=%d",
					width, theme, m.ScrollWidth, m.InnerWidth)
			} else {
				t.Logf("%dpx %s: OK (scrollWidth=%s <= innerWidth=%s)", width, theme, strconv.Itoa(m.ScrollWidth), strconv.Itoa(m.InnerWidth))
			}
		}
	}
}
