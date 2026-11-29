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

// TestDashboardMobileNoHorizontalOverflow renders the dashboard in headless
// Chromium at phone and desktop widths, with several small jobs on one machine
// and an offline machine, and checks that nothing overflows sideways, no job
// row's text is clipped, every job has a memory and a cores segment, hovering
// a segment highlights its row, and the offline machine's figures say how old
// they are. Set TAKT_DASHBOARD_SHOTS to a directory to also save screenshots.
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
		Docker: &model.DockerEngine{Platform: "linux/amd64", CPUs: 12, MemMB: 31736, Compose: true},
		GPUs:   []model.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 3090", MemMB: 24576, MemUsedMB: 1200, UtilPct: 35, TempC: 52}},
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
	// An offline Mac whose last figures are an hour old.
	mini := model.Machine{
		Name: "mac-mini", Hostname: "carmines-mac-mini", SSHHost: "carmines-mac-mini.local", OS: "darwin", Arch: "arm64",
		Cores: 10, CPUUsePct: 50, MemTotalMB: 16384, MemAvailMB: 7500, FreeDiskGB: 120,
		Online: false, OfflineSince: now.Add(-50 * time.Minute), LastSuccessAt: now.Add(-55 * time.Minute), LastProbeAt: now.Add(-10 * time.Second),
	}
	_ = c.store.UpsertMachine(mini)
	c.recordTelemetry(mini)

	// A second Mac still downloading its images: yellow, with progress, and
	// the Xcode image as a note that holds only its own jobs.
	mini2 := model.Machine{
		Name: "mac-studio", OS: "darwin", Arch: "arm64", Link: true, Cores: 12, MemTotalMB: 32768, MemAvailMB: 28000,
		Online: true, LastProbeAt: now, LastSuccessAt: now,
		Readiness: []model.ReadyItem{
			{What: "macOS image", Detail: "downloading 45% of 27.1 GB", Percent: 45, Blocking: true},
			{What: "macOS Xcode image", Detail: "waiting to download"},
		},
	}
	_ = c.store.UpsertMachine(mini2)
	// A Linux laptop whose Docker isn't usable yet: yellow, with the fix.
	laptop := model.Machine{
		Name: "zenbook", OS: "linux", Arch: "amd64", Link: true, Cores: 24, MemTotalMB: 31180, MemAvailMB: 26000,
		Online: true, LastProbeAt: now, LastSuccessAt: now,
		Readiness: []model.ReadyItem{{What: "Docker", Detail: "not running", Fix: "sudo systemctl enable --now docker", Blocking: true}},
	}
	_ = c.store.UpsertMachine(laptop)
	// A machine Takt put to sleep: grey, with a Wake button.
	sleeper := model.Machine{
		Name: "nuc", OS: "linux", Arch: "amd64", Link: true, Cores: 4, MemTotalMB: 16000, MemAvailMB: 12000,
		Online: false, AsleepSince: now.Add(-20 * time.Minute), LastSuccessAt: now.Add(-21 * time.Minute),
	}
	_ = c.store.UpsertMachine(sleeper)

	_ = c.store.SaveJob(model.Job{
		ID: "20261129-033000-run1", Project: "chatwithwork", Kind: "Chat with Work: system tests, shard 1/2",
		Command:     "script/takt-ci shard-system 0 2 --extra-very-long-command-argument-that-must-not-overflow-viewport",
		RequestedBy: "Claude Code (w1:pBV)", WorkDir: "/home/carmine/Work/chatwithwork",
		Priority: model.PriorityShip, State: model.StateRunning, Machine: "local",
		Needs: model.Needs{Cores: 4, MemMB: 8192, Features: []string{"browser"}}, CreatedAt: now.Add(-2 * time.Minute), StartedAt: now.Add(-2 * time.Minute),
	})
	// Several small jobs on one machine: under the old card layout these were too narrow to read.
	small := []struct {
		id, project, kind, who string
		prio                   model.Priority
		cores, mem             int
		container              bool
	}{
		{"flow-a", "chatwithwork", "Chat with Work: system tests, shard 2/2", "Claude Code (w1:pBV)", model.PriorityCheck, 4, 9216, true},
		{"flow-b", "takt", "takt: dashboard go test ./internal/coord", "Claude Code (w3:xQ2)", model.PriorityCheck, 2, 2048, false},
		{"flow-c", "rubyllm", "RubyLLM: record gpustack cassettes", "Codex", model.PriorityExplore, 1, 1024, false},
		{"flow-d", "films", "omacal launch: hf-flicker check", "Antigravity", model.PriorityIdle, 1, 768, false},
		{"flow-e", "solco", "Solco: rubocop", "Claude Code (w2:aZ9)", model.PriorityShip, 2, 1536, true},
	}
	for i, s := range small {
		j := model.Job{
			ID: "20261129-033000-" + s.id, Project: s.project, Kind: s.kind, RequestedBy: s.who,
			Command: "script/takt-ci " + s.id,
			WorkDir: "/home/carmine/Code/" + s.project, SnapshotRef: "refs/takt/snap-" + s.id,
			Priority: s.prio, State: model.StateRunning, Machine: "flow",
			Needs:     model.Needs{Cores: s.cores, MemMB: s.mem},
			CreatedAt: now.Add(-time.Duration(i+1) * time.Minute), StartedAt: now.Add(-time.Duration(i+1) * 47 * time.Second),
		}
		if s.container {
			j.Container = &model.Container{Source: "Dockerfile"}
		}
		_ = c.store.SaveJob(j)
	}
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

	// Serve the dashboard inside an iframe of the asked width, with a script that
	// measures it once it has rendered and writes the result into the DOM.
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
    const clipped = [];
    fd.querySelectorAll('.jrow-name, .jrow-who, .jrow-meta span, .proj-tag').forEach(el => {
      if (el.scrollWidth > el.clientWidth + 1) clipped.push(el.textContent.trim());
    });
    const flowLane = fd.querySelector('.lane[data-machine="flow"]');
    const rows = flowLane ? flowLane.querySelectorAll('.jrow').length : 0;
    const segs = flowLane ? flowLane.querySelectorAll('.seg').length : 0;
    let hoverOK = false;
    const seg = flowLane && flowLane.querySelector('.strip .seg');
    if (seg) {
      seg.dispatchEvent(new fw.MouseEvent('mouseover', { bubbles: true }));
      const id = seg.getAttribute('data-job-id');
      const row = flowLane.querySelector('.jrow[data-job-id="' + id + '"]');
      hoverOK = !!row && row.classList.contains('hl') && flowLane.querySelectorAll('.jrow.hl').length === 1;
    }
    const mini = fd.querySelector('.lane[data-machine="mac-mini"] .lane-stats');
    const res = {
      innerWidth: fw.innerWidth, scrollWidth: fd.documentElement.scrollWidth,
      clipped, rows, segs, hoverOK,
      staleOK: !!mini && mini.classList.contains('stale') && /as of \d\d:\d\d/.test(mini.textContent),
      statesOK: !!fd.querySelector('.lane[data-machine="mac-studio"] .dot.warn')
        && /downloading 45%% of 27.1 GB/.test(fd.querySelector('.lane[data-machine="mac-studio"] .ready-list').textContent)
        && !!fd.querySelector('.lane[data-machine="zenbook"] .ri-fix')
        && !!fd.querySelector('.lane[data-machine="nuc"] .dot.asleep')
        && !!fd.querySelector('.lane[data-machine="nuc"] .wake-btn'),
    };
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

	for _, width := range []int{360, 390, 412, 768, 1280} {
		for _, theme := range []string{"light", "dark"} {
			url := fmt.Sprintf("%s/measure?w=%d&theme=%s", mts.URL, width, theme)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			out, err := exec.CommandContext(ctx, chromeBin,
				"--headless=new", "--disable-gpu",
				"--window-size=1440,1000",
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
				InnerWidth  int      `json:"innerWidth"`
				ScrollWidth int      `json:"scrollWidth"`
				Clipped     []string `json:"clipped"`
				Rows        int      `json:"rows"`
				Segs        int      `json:"segs"`
				HoverOK     bool     `json:"hoverOK"`
				StaleOK     bool     `json:"staleOK"`
				StatesOK    bool     `json:"statesOK"`
			}
			if err := json.Unmarshal([]byte(strings.ReplaceAll(rest[:end], "&amp;", "&")), &m); err != nil {
				t.Fatalf("parse overflow-result %q: %v", rest[:end], err)
			}
			if m.InnerWidth != width {
				t.Fatalf("expected iframe innerWidth=%d, got %d", width, m.InnerWidth)
			}
			if m.ScrollWidth > m.InnerWidth {
				t.Errorf("horizontal overflow at %dpx (%s): scrollWidth=%d > innerWidth=%d",
					width, theme, m.ScrollWidth, m.InnerWidth)
			}
			if len(m.Clipped) > 0 {
				t.Errorf("job row text clipped at %dpx (%s): %q", width, theme, m.Clipped)
			}
			if m.Rows != len(small) || m.Segs != 2*len(small) {
				t.Errorf("flow at %dpx (%s): %d rows and %d segments, want %d and %d", width, theme, m.Rows, m.Segs, len(small), 2*len(small))
			}
			if !m.HoverOK {
				t.Errorf("hovering a segment did not highlight just its row at %dpx (%s)", width, theme)
			}
			if !m.StaleOK {
				t.Errorf("offline mac-mini's figures are not marked stale at %dpx (%s)", width, theme)
			}
			if !m.StatesOK {
				t.Errorf("getting ready, needs setup or asleep isn't shown with its dot, progress, fix and Wake button at %dpx (%s)", width, theme)
			}
			if !t.Failed() {
				t.Logf("%dpx %s: OK (scrollWidth=%d <= innerWidth=%d)", width, theme, m.ScrollWidth, m.InnerWidth)
			}
		}
	}

	if dir := os.Getenv("TAKT_DASHBOARD_SHOTS"); dir != "" {
		for _, shot := range []struct {
			name, theme string
			w, h        int
		}{{"desktop-light", "light", 1440, 1500}, {"desktop-dark", "dark", 1440, 1500}, {"phone-light", "light", 390, 2600}, {"phone-dark", "dark", 390, 2600}} {
			path := filepath.Join(dir, "dashboard-"+shot.name+".png")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--hide-scrollbars",
				fmt.Sprintf("--window-size=%d,%d", shot.w, shot.h), "--virtual-time-budget=1500",
				"--screenshot="+path, fmt.Sprintf("%s/?theme=%s&nosse=1", mts.URL, shot.theme)).Run()
			cancel()
			if err != nil {
				t.Fatalf("screenshot %s: %v", shot.name, err)
			}
			t.Logf("screenshot %s", path)
		}
	}
}
