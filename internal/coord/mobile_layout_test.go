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
	"takt.now/takt/internal/power"
)

// TestDashboardMobileNoHorizontalOverflow renders the dashboard in headless
// Chromium at phone and desktop widths, with several small jobs on one machine
// and an offline machine, and checks that nothing overflows sideways, no job
// row's text is clipped, every job has a memory and a cores segment, hovering
// a segment highlights its row, and the offline machine's figures say how old
// they are. It does the same for the compact view (?view=compact): one row per
// online machine, the asleep, offline and waiting-for-login machines on one
// line, and every running job in one list that expands on a click. A
// stopped machine shows its dot, "stopped since", Use for jobs and no jobs, in
// both views; an online one shows Stop using, right of Auto-sleep.
// Auto-sleep is a toggle on machines Takt can sleep: pressed and filled for
// flow, an outline for the zenbook, labelled just "Auto-sleep". A machine
// that can't shows "Can't auto-sleep", which opens a card under its header
// with the reason, each fix with a Copy button (the thinkpad has both a wake
// and a suspend problem) and Check again, which closes the card once the fix
// took; the coordinator's machine shows none of it. Set
// TAKT_DASHBOARD_SHOTS to a directory to also save screenshots of both views.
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
		Cores: 12, CPUUsePct: 90, Load1: 5.4, MemTotalMB: 32768, MemAvailMB: 24000, FreeDiskGB: 400, Online: true,
		Docker: &model.DockerEngine{Platform: "linux/amd64", CPUs: 12, MemMB: 31736, Compose: true},
		Power:  &power.Info{Wakeable: true, CanSuspend: true, MAC: "30:c5:99:a8:ed:44", Broadcast: "192.168.8.255"}, AutoSleep: true,
		// Two cards: the NVIDIA module as before, and an AMD one with its
		// capabilities as tags (Polaris: no rocm).
		GPUs: []model.GPU{
			{Vendor: "nvidia", Driver: "nvidia", Model: "NVIDIA GeForce RTX 3090", MemMB: 24576, MemUsedMB: 1200, UtilPct: 35, TempC: 52, Caps: []string{"cuda", "nvenc", "vulkan", "opengl"}},
			{Vendor: "amd", Driver: "amdgpu", Model: "AMD Radeon RX 570", Target: "gfx803", MemMB: 4096, MemUsedMB: 940, UtilPct: 12, TempC: 48, PowerW: 35, Caps: []string{"vaapi", "vulkan", "opengl"}},
		},
		Features: []string{"linux", "amd64", "docker", "cuda", "nvenc", "vaapi", "vulkan", "opengl"},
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
		Power: &power.Info{CanSuspend: true, Reason: "it reaches the LAN through a USB adapter", Fix: "plug the cable into the built-in port"},
		Readiness: []model.ReadyItem{
			{What: "macOS image", Detail: "downloading 45% of 27.1 GB", Percent: 45, Blocking: true},
			{What: "macOS Xcode image", Detail: "waiting to download"},
		},
	}
	_ = c.store.UpsertMachine(mini2)
	// A Linux laptop whose Docker isn't usable yet: yellow, with the fix.
	laptop := model.Machine{
		Name: "zenbook", OS: "linux", Arch: "amd64", Link: true, Cores: 24, MemTotalMB: 31180, MemAvailMB: 26000,
		Online: true, LastProbeAt: now, LastSuccessAt: now, Power: &power.Info{Wakeable: true, CanSuspend: true},
		Readiness: []model.ReadyItem{{What: "Docker", Detail: "not running", Fix: "sudo systemctl enable --now docker", Blocking: true}},
		// An iGPU: shared memory, no live figures, its capabilities instead.
		GPUs: []model.GPU{{Vendor: "intel", Driver: "xe", Model: "Intel Arc Graphics", Shared: true, Caps: []string{"vaapi", "vulkan", "opengl"}}},
	}
	_ = c.store.UpsertMachine(laptop)
	// A machine Takt put to sleep: grey, with a Wake button.
	sleeper := model.Machine{
		Name: "nuc", OS: "linux", Arch: "amd64", Link: true, Cores: 4, MemTotalMB: 16000, MemAvailMB: 12000,
		Online: false, AsleepSince: now.Add(-20 * time.Minute), LastSuccessAt: now.Add(-21 * time.Minute),
	}
	_ = c.store.UpsertMachine(sleeper)
	// A FileVault Mac that shut down: it waits for someone to log in.
	air := model.Machine{
		Name: "macbook-air", OS: "darwin", Arch: "arm64", Link: true, Cores: 8, MemTotalMB: 16384, MemAvailMB: 12000,
		Online: false, FileVault: true, ShutDownAt: now.Add(-3 * time.Hour), OfflineSince: now.Add(-3 * time.Hour),
	}
	_ = c.store.UpsertMachine(air)
	// A laptop someone stopped using: it runs nothing. It can't auto-sleep
	// for two reasons, each with its fix.
	thinkpad := model.Machine{
		Name: "thinkpad", OS: "linux", Arch: "amd64", Link: true, Cores: 16, MemTotalMB: 32768, MemAvailMB: 20000,
		Online: true, LastProbeAt: now, LastSuccessAt: now, PausedSince: now.Add(-25 * time.Minute),
		Power: &power.Info{Iface: "enp3s0", MAC: "8c:16:45:aa:bb:cc",
			Reason: "Wake-on-LAN is off on enp3s0", Fix: `sudo nmcli connection modify "Wired connection 1" 802-3-ethernet.wake-on-lan magic && sudo nmcli connection up "Wired connection 1"`,
			SuspendFix: power.PolkitSuspendRule("carmine")},
	}
	_ = c.store.UpsertMachine(thinkpad)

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
		if s.id == "flow-b" {
			// What flow's lane already says: the machine, its OS and arch.
			j.Needs.Features = []string{"on:flow", "amd64", "linux"}
		}
		_ = c.store.SaveJob(j)
	}
	_ = c.store.SaveJob(model.Job{
		ID: "20261129-033000-q1", Project: "chatwithwork", Kind: "Chat with Work: unit tests, shard 2/2",
		Command: "script/takt-ci shard-unit 1 2", RequestedBy: "Antigravity", Priority: model.PriorityCheck,
		State: model.StateQueued, Needs: model.Needs{Cores: 4, MemMB: 4096}, CreatedAt: now.Add(-30 * time.Second),
	})
	// The coordinator's machine is chalk, full like flow: container jobs
	// that fit neither wait for the same room, which the queue says once.
	if local, ok, _ := c.store.GetMachine("local"); ok {
		local.Hostname, local.Online, local.Cores, local.CPUUsePct = "chalk", true, 4, 90
		local.MemTotalMB, local.MemAvailMB = 16384, 12000
		local.Docker = &model.DockerEngine{Platform: "linux/amd64", CPUs: 4, MemMB: 16384}
		_ = c.store.UpsertMachine(local)
	}
	shared := []struct {
		id, kind, who, dir, project string
		cores, mem                  int
	}{
		{"q-s1", "takt: queue cleanup check", "Claude Code (w1:pBZ)", "/home/carmine/Code/takt/.claude/worktrees/agent-ad884088a6a325bee", "agent-ad884088a6a325bee", 8, 12288},
		{"q-s2", "Chat with Work: system tests, shard 1/4", "Codex", "/home/carmine/Work/chatwithwork", "chatwithwork", 6, 8192},
		{"q-s3", "RubyLLM: full suite", "Claude Code (w2:aZ9)", "/home/carmine/Code/ruby_llm", "ruby_llm", 8, 6144},
	}
	for i, s := range shared {
		_ = c.store.SaveJob(model.Job{
			ID: "20261129-033000-" + s.id, Project: s.project, Kind: s.kind, RequestedBy: s.who, WorkDir: s.dir,
			Command: "script/check", SnapshotRef: "refs/takt/snap-" + s.id, Container: &model.Container{Source: "Dockerfile"},
			Priority: model.PriorityCheck, State: model.StateQueued, Needs: model.Needs{Cores: s.cores, MemMB: s.mem},
			CreatedAt: now.Add(-time.Duration(7+i) * time.Minute),
		})
	}
	// Takt's canary, pinned to flow by the operator.
	_ = c.store.SaveJob(model.Job{
		ID: "20261129-033000-q-canary", Project: "takt", Kind: "takt: deploy canary", RequestedBy: "takt deploy",
		Command: "takt canary-job", SnapshotRef: "refs/takt/snap-canary", Container: &model.Container{Source: "Dockerfile"},
		Priority: model.PriorityShip, State: model.StateQueued, PinMachine: "flow",
		Needs: model.Needs{Cores: 6, MemMB: 4096, Features: []string{"on:flow"}}, CreatedAt: now.Add(-3 * time.Minute),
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
		view := r.URL.Query().Get("view")
		src := fmt.Sprintf("/?theme=%s&view=%s&expand=local,flow&log=open&nosse=1&power=thinkpad", theme, view)
		html := fmt.Sprintf(`<!doctype html><html><body style="margin:0"><iframe id="f" src="%s" style="width:%spx;height:900px;border:0"></iframe><script>
document.getElementById('f').addEventListener('load', () => {
  setTimeout(async () => {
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
    const compact = fd.getElementById('compact');
    const cRow = (name) => compact.querySelector('.c-mrow[data-machine="' + name + '"]');
    const cAway = (name) => compact.querySelector('.c-away-item[data-machine="' + name + '"]');
    const shown = (el) => !!el && el.getClientRects().length > 0;
    // Nothing in the compact view may reach past the viewport's right edge.
    const outside = [];
    compact.querySelectorAll('*').forEach(el => {
      const r = el.getBoundingClientRect();
      if (r.width && r.right > fw.innerWidth + 1) outside.push(el.className + ': ' + el.textContent.trim().slice(0, 40));
    });
    const cJobs = [...compact.querySelectorAll('.c-jrow')];
    // The Auto-sleep toggle: one label, pressed and filled when on, an
    // outline when off.
    const toggleOK = (root, name, on) => {
      const t = root.querySelector('[data-autosleep="' + name + '"]');
      if (!shown(t) || t.textContent !== 'Auto-sleep' || t.getAttribute('aria-pressed') !== String(on)) return false;
      const bg = fw.getComputedStyle(t).backgroundColor;
      const clear = bg === 'transparent' || bg === 'rgba(0, 0, 0, 0)';
      return on ? !clear : clear;
    };
    // Stop using sits right of Auto-sleep, or after it on the next line
    // where the buttons wrap.
    const stopRightOfToggle = (root, name) => {
      const t = root.querySelector('[data-autosleep="' + name + '"]');
      const s = root.querySelector('.wake-btn[data-pause="' + name + '"]');
      return shown(t) && shown(s) && s.textContent === 'Stop using' && !!(t.compareDocumentPosition(s) & fw.Node.DOCUMENT_POSITION_FOLLOWING)
        && (s.getBoundingClientRect().left >= t.getBoundingClientRect().right - 1 || s.getBoundingClientRect().top >= t.getBoundingClientRect().bottom - 1);
    };
    // The open Can't auto-sleep card: under the header, both problems in
    // plain words, each fix in a code block with Copy, and Check again.
    const cardOK = (root, head) => {
      const card = root && root.querySelector('.power-card');
      if (!shown(card) || !(head.compareDocumentPosition(card) & fw.Node.DOCUMENT_POSITION_FOLLOWING)) return false;
      const items = [...card.querySelectorAll('.pc-item')];
      const pres = items.map(i => i.querySelector('pre'));
      const btn = root.querySelector('.cant-sleep[data-power="thinkpad"]');
      return items.length === 2 && /can't wake it/.test(items[0].textContent) && /Wake-on-LAN is off on enp3s0\./.test(items[0].textContent)
        && /can't put it to sleep/.test(items[1].textContent) && /without a password/.test(items[1].textContent)
        && pres.every(shown) && /nmcli connection modify/.test(pres[0].textContent) && /polkit\.addRule/.test(pres[1].textContent)
        && /Run this on thinkpad:/.test(items[0].textContent)
        && card.querySelectorAll('.pc-copy').length === 2 && [...card.querySelectorAll('.pc-copy')].every(b => shown(b) && b.textContent === 'Copy')
        && shown(card.querySelector('[data-check-again="thinkpad"]')) && card.querySelector('[data-check-again="thinkpad"]').textContent === 'Check again'
        && !!btn && btn.getAttribute('aria-expanded') === 'true';
    };
    const tagsOf = (id) => {
      const row = compact.querySelector('.c-jrow[data-job-id="' + id + '"]');
      return row ? [...row.querySelectorAll('.c-tag')].map(t => t.textContent).join(',') : 'missing';
    };
    let expandOK = false;
    const first = cJobs[0];
    if (first && shown(compact)) {
      const who = first.querySelector('.c-who');
      const hiddenBefore = !shown(who) && !shown(first.querySelector('.cmd-full'));
      first.dispatchEvent(new fw.MouseEvent('click', { bubbles: true }));
      const again = compact.querySelector('.c-jrow[data-job-id="' + first.getAttribute('data-job-id') + '"]');
      expandOK = hiddenBefore && again.classList.contains('expanded') && shown(again.querySelector('.cmd-full')) && shown(again.querySelector('.c-who'));
      first.dispatchEvent(new fw.MouseEvent('click', { bubbles: true }));
    }
    const res = {
      innerWidth: fw.innerWidth, scrollWidth: fd.documentElement.scrollWidth,
      clipped, rows, segs, hoverOK,
      staleOK: !!mini && mini.style.display === 'none' && mini.textContent.trim() === '',
      statesOK: !!fd.querySelector('.lane[data-machine="mac-studio"] .dot.warn')
        && /downloading 45%% of 27.1 GB/.test(fd.querySelector('.lane[data-machine="mac-studio"] .ready-list').textContent)
        && !!fd.querySelector('.lane[data-machine="zenbook"] .ri-fix')
        && !!fd.querySelector('.lane[data-machine="nuc"] .dot.asleep')
        && !!fd.querySelector('.lane[data-machine="nuc"] .wake-btn'),
      pausedOK: (() => {
        const lane = fd.querySelector('.lane[data-machine="thinkpad"]');
        const flow = fd.querySelector('.lane[data-machine="flow"]');
        const use = lane && lane.querySelector('.wake-btn[data-resume="thinkpad"]');
        return !!lane && !!lane.querySelector('.dot.paused') && /stopped since/.test(lane.querySelector('.lane-head').textContent)
          && shown(use) && use.textContent === 'Use for jobs' && !lane.querySelector('[data-pause]')
          && lane.querySelectorAll('.jrow').length === 0 && /^Stopped/.test(lane.querySelector('.jobrows').textContent.trim())
          && !!flow && stopRightOfToggle(flow.querySelector('.lane-head'), 'flow')
          && !fd.querySelector('.lane[data-machine="mac-mini"] [data-pause]');
      })(),
      sleepOK: (() => {
        const head = (n) => fd.querySelector('.lane[data-machine="' + n + '"] .lane-head');
        const cant = head('mac-studio') && head('mac-studio').querySelector('.cant-sleep');
        return toggleOK(head('flow'), 'flow', true) && toggleOK(head('zenbook'), 'zenbook', false)
          && shown(cant) && cant.textContent === "Can't auto-sleep" && cant.getAttribute('aria-expanded') === 'false'
          && !head('mac-studio').querySelector('[data-autosleep]')
          && !fd.querySelector('.lane[data-machine="mac-studio"] .power-card')
          && !head('local').querySelector('[data-autosleep], .cant-sleep');
      })(),
      powerOK: cardOK(fd.querySelector('.lane[data-machine="thinkpad"]'), fd.querySelector('.lane[data-machine="thinkpad"] .lane-head')),
      viewBtn: fd.getElementById('view-btn').textContent,
      compactShown: shown(compact), lanesShown: shown(fd.getElementById('lanes')),
      queueShown: shown(fd.querySelector('.queue-col')),
      cRows: [...compact.querySelectorAll('.c-mrow')].map(r => r.getAttribute('data-machine')),
      cFlowSegs: cRow('flow') ? cRow('flow').querySelectorAll('.seg').length : 0,
      cFlowCount: cRow('flow') ? cRow('flow').querySelector('.c-count').textContent.trim() : '',
      cJobs: cJobs.length, outside, expandOK,
      cStatesOK: !!cRow('mac-studio') && !!cRow('mac-studio').querySelector('.dot.warn') && /getting ready 45%%/.test(cRow('mac-studio').textContent)
        && !!cRow('zenbook') && /needs setup/.test(cRow('zenbook').textContent)
        && !!cAway('nuc') && !!cAway('nuc').querySelector('.dot.asleep') && shown(cAway('nuc').querySelector('.wake-btn[data-wake="nuc"]'))
        && !!cAway('mac-mini') && !!cAway('mac-mini').querySelector('.dot.offline') && /offline since/.test(cAway('mac-mini').textContent)
        && !!cAway('macbook-air') && !!cAway('macbook-air').querySelector('.dot.warn') && /waiting for login since/.test(cAway('macbook-air').textContent),
      cPausedOK: !!cRow('thinkpad') && !!cRow('thinkpad').querySelector('.dot.paused') && /stopped since/.test(cRow('thinkpad').textContent)
        && shown(cRow('thinkpad').querySelector('.wake-btn[data-resume="thinkpad"]')) && cRow('thinkpad').querySelector('.c-count').textContent.trim() === 'Stopped'
        && !!cRow('flow') && stopRightOfToggle(cRow('flow').querySelector('.c-id'), 'flow'),
      cSleepOK: !!cRow('flow') && toggleOK(cRow('flow'), 'flow', true) && !!cRow('zenbook') && toggleOK(cRow('zenbook'), 'zenbook', false)
        && shown(cRow('mac-studio') && cRow('mac-studio').querySelector('.cant-sleep'))
        && !compact.querySelector('.c-mrow[data-machine="local"] [data-autosleep]'),
      cPowerOK: !!cRow('thinkpad') && cardOK(cRow('thinkpad'), cRow('thinkpad').querySelector('.c-id')),
      gpuOK: (() => {
        const lane = fd.querySelector('.lane[data-machine="flow"]');
        if (!lane) return false;
        const mods = [...lane.querySelectorAll('.lane-stats .oma-mod')].filter(m => /^GPU: /.test(m.title));
        const caps = [...lane.querySelectorAll('.oma-drawer .gpu-cap')].map(c => c.textContent).join(',');
        const hdrs = [...lane.querySelectorAll('.oma-drawer .oma-card-hdr .right')].map(h => h.textContent).join('|');
        return mods.length === 2 && /AMD Radeon RX 570/.test(mods[1].title) && /vaapi/.test(mods[1].title)
          && caps === 'cuda,nvenc,vulkan,opengl,vaapi,vulkan,opengl'
          && /NVIDIA GeForce RTX 3090/.test(hdrs) && /AMD Radeon RX 570 · gfx803/.test(hdrs);
      })(),
      cTags: tagsOf('20261129-033000-run1') + '|' + tagsOf('20261129-033000-flow-b'),
      fullMeta: (() => {
        const r = fd.querySelector('.lane[data-machine="flow"] .jrow[data-job-id="20261129-033000-flow-b"] .jrow-meta');
        return r ? r.textContent.replace(/\s+/g, ' ').trim() : 'missing';
      })(),
      cRunMachine: (() => {
        const r = compact.querySelector('.c-jrow[data-job-id="20261129-033000-run1"] .jrow-meta strong');
        return r ? r.textContent : 'missing';
      })(),
      queue: (() => {
        const q = fd.getElementById('q-list');
        const card = (id) => q.querySelector('.q-item[data-job-id="20261129-033000-' + id + '"]');
        const sharedIds = ['q-s1', 'q-s2', 'q-s3'];
        const rooms = [...q.querySelectorAll('.q-room')];
        const lines = [...q.querySelectorAll('.q-line')];
        return {
          rooms: rooms.length, roomText: rooms[0] ? rooms[0].textContent.replace(/\s+/g, ' ').trim() : '',
          sharedCards: sharedIds.filter(id => card(id)).length,
          sharedOwnWhy: sharedIds.filter(id => card(id) && shown(card(id).querySelector('.chain-tag, .q-line-why'))).length,
          canary: card('q-canary') ? card('q-canary').innerText : 'missing',
          more: /more\)/.test(q.textContent),
          worktree: card('q-s1') ? card('q-s1').textContent.replace(/\s+/g, ' ') : 'missing',
          items: q.querySelectorAll('.q-item').length, lines: lines.length,
          tallLines: lines.filter(l => l.getBoundingClientRect().height > 30).map(l => l.textContent.replace(/\s+/g, ' ').trim()),
        };
      })(),
    };
    // A compact queue line expands to its requester, full reason and command.
    let qExpandOK = false;
    const qLine = fd.querySelector('#q-list .q-line[data-job-id="20261129-033000-q-s1"]');
    if (qLine) {
      const hidden = !shown(qLine.querySelector('.q-detail')) && !shown(qLine.querySelector('.cmd-full'));
      qLine.click();
      qExpandOK = hidden && qLine.classList.contains('expanded') && shown(qLine.querySelector('.q-detail-who'))
        && /Claude Code \(w1:pBZ\) · takt/.test(qLine.querySelector('.q-detail-who').textContent)
        && shown(qLine.querySelector('.q-detail-why')) && shown(qLine.querySelector('.cmd-full'));
      qLine.click();
    }
    res.qExpandOK = qExpandOK;
    // Clicks change what is shown, so they come after the checks above.
    // Open mac-studio's card, then check again after its fix took: the
    // card closes and the Auto-sleep toggle takes its place.
    const scope = shown(compact) ? () => cRow('mac-studio') : () => fd.querySelector('.lane[data-machine="mac-studio"]');
    let checkOK = false;
    if (scope()) {
      scope().querySelector('.cant-sleep').dispatchEvent(new fw.MouseEvent('click', { bubbles: true }));
      const opened = scope().querySelector('.power-card');
      const said = !!opened && /USB adapter/.test(opened.textContent) && scope().querySelector('.cant-sleep').getAttribute('aria-expanded') === 'true';
      let asked = '';
      fw.fetch = async (url, opts) => {
        asked = url + ' ' + opts.headers['X-Takt'] + ' ' + opts.body;
        return { ok: true, json: async () => ({ name: 'mac-studio', online: true, power: { wakeable: true, can_suspend: true }, sleep_why_not: '' }) };
      };
      opened.querySelector('[data-check-again="mac-studio"]').dispatchEvent(new fw.MouseEvent('click', { bubbles: true }));
      await new Promise(r => setTimeout(r, 60));
      const toggle = scope().querySelector('[data-autosleep="mac-studio"]');
      checkOK = said && asked === '/api/check-again 1 {"machine":"mac-studio"}' && !scope().querySelector('.power-card')
        && shown(toggle) && toggle.getAttribute('aria-pressed') === 'false';
    }
    // Copy puts the fix on the clipboard.
    let copyOK = false;
    const copyScope = shown(compact) ? cRow('thinkpad') : fd.querySelector('.lane[data-machine="thinkpad"]');
    if (copyScope && copyScope.querySelector('.pc-copy')) {
      let clip = '';
      Object.defineProperty(fw.navigator, 'clipboard', { configurable: true, value: { writeText: async (t) => { clip = t; } } });
      copyScope.querySelectorAll('.pc-copy')[1].dispatchEvent(new fw.MouseEvent('click', { bubbles: true }));
      await new Promise(r => setTimeout(r, 30));
      const again = (shown(compact) ? cRow('thinkpad') : fd.querySelector('.lane[data-machine="thinkpad"]')).querySelectorAll('.pc-copy')[1];
      copyOK = /polkit\.addRule/.test(clip) && clip.startsWith('sudo tee') && again.textContent === 'Copied';
    }
    Object.assign(res, { checkOK, copyOK });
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

	for _, view := range []string{"full", "compact"} {
		for _, width := range []int{360, 390, 412, 768, 1280} {
			for _, theme := range []string{"light", "dark"} {
				measure(t, chromeBin, mts.URL, view, width, theme, len(small))
			}
		}
	}

	if dir := os.Getenv("TAKT_DASHBOARD_SHOTS"); dir != "" {
		for _, view := range []string{"full", "compact"} {
			for _, shot := range []struct {
				name, theme string
				w, h        int
			}{{"desktop-light", "light", 1280, 1500}, {"desktop-dark", "dark", 1280, 1500}, {"phone-light", "light", 390, 2600}, {"phone-dark", "dark", 390, 2600}} {
				path := filepath.Join(dir, "dashboard-"+view+"-"+shot.name+".png")
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				err := exec.CommandContext(ctx, chromeBin, "--headless=new", "--disable-gpu", "--hide-scrollbars",
					fmt.Sprintf("--window-size=%d,%d", shot.w, shot.h), "--virtual-time-budget=1500",
					"--screenshot="+path, fmt.Sprintf("%s/?theme=%s&view=%s&nosse=1&power=thinkpad", mts.URL, shot.theme, view)).Run()
				cancel()
				if err != nil {
					t.Fatalf("screenshot %s %s: %v", view, shot.name, err)
				}
				t.Logf("screenshot %s", path)
			}
		}
	}
}

// measure loads the dashboard in one view at one width and theme inside the
// /measure page and checks what that view must show.
func measure(t *testing.T, chromeBin, base, view string, width int, theme string, small int) {
	t.Helper()
	url := fmt.Sprintf("%s/measure?w=%d&theme=%s&view=%s", base, width, theme, view)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	out, err := exec.CommandContext(ctx, chromeBin,
		"--headless=new", "--disable-gpu",
		"--window-size=1440,1000",
		"--virtual-time-budget=1200",
		"--dump-dom", url,
	).Output()
	cancel()
	if err != nil {
		t.Fatalf("chromium %s %dpx %s failed: %v", view, width, theme, err)
	}
	dom := string(out)
	start := strings.Index(dom, `<pre id="overflow-result">`)
	if start < 0 {
		t.Fatalf("missing overflow-result in %s view at %dpx %s", view, width, theme)
	}
	rest := dom[start+len(`<pre id="overflow-result">`):]
	end := strings.Index(rest, `</pre>`)
	if end < 0 {
		t.Fatalf("unterminated overflow-result in %s view at %dpx %s", view, width, theme)
	}
	var m struct {
		InnerWidth   int      `json:"innerWidth"`
		ScrollWidth  int      `json:"scrollWidth"`
		Clipped      []string `json:"clipped"`
		Rows         int      `json:"rows"`
		Segs         int      `json:"segs"`
		HoverOK      bool     `json:"hoverOK"`
		StaleOK      bool     `json:"staleOK"`
		StatesOK     bool     `json:"statesOK"`
		PausedOK     bool     `json:"pausedOK"`
		PowerOK      bool     `json:"powerOK"`
		CPowerOK     bool     `json:"cPowerOK"`
		CheckOK      bool     `json:"checkOK"`
		CopyOK       bool     `json:"copyOK"`
		CPausedOK    bool     `json:"cPausedOK"`
		SleepOK      bool     `json:"sleepOK"`
		CSleepOK     bool     `json:"cSleepOK"`
		ViewBtn      string   `json:"viewBtn"`
		CompactShown bool     `json:"compactShown"`
		LanesShown   bool     `json:"lanesShown"`
		QueueShown   bool     `json:"queueShown"`
		CRows        []string `json:"cRows"`
		CFlowSegs    int      `json:"cFlowSegs"`
		CFlowCount   string   `json:"cFlowCount"`
		CJobs        int      `json:"cJobs"`
		Outside      []string `json:"outside"`
		ExpandOK     bool     `json:"expandOK"`
		CStatesOK    bool     `json:"cStatesOK"`
		CTags        string   `json:"cTags"`
		GPUOK        bool     `json:"gpuOK"`
		FullMeta     string   `json:"fullMeta"`
		CRunMachine  string   `json:"cRunMachine"`
		QExpandOK    bool     `json:"qExpandOK"`
		Queue        struct {
			Rooms        int      `json:"rooms"`
			RoomText     string   `json:"roomText"`
			SharedCards  int      `json:"sharedCards"`
			SharedOwnWhy int      `json:"sharedOwnWhy"`
			Canary       string   `json:"canary"`
			More         bool     `json:"more"`
			Worktree     string   `json:"worktree"`
			Items        int      `json:"items"`
			Lines        int      `json:"lines"`
			TallLines    []string `json:"tallLines"`
		} `json:"queue"`
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(rest[:end], "&amp;", "&")), &m); err != nil {
		t.Fatalf("parse overflow-result %q: %v", rest[:end], err)
	}
	at := fmt.Sprintf("%s view at %dpx (%s)", view, width, theme)
	failed := t.Failed()
	if m.InnerWidth != width {
		t.Fatalf("expected iframe innerWidth=%d, got %d", width, m.InnerWidth)
	}
	if m.ScrollWidth > m.InnerWidth {
		t.Errorf("horizontal overflow in %s: scrollWidth=%d > innerWidth=%d", at, m.ScrollWidth, m.InnerWidth)
	}
	if len(m.Clipped) > 0 {
		t.Errorf("job row text clipped in %s: %q", at, m.Clipped)
	}
	if !m.QueueShown {
		t.Errorf("queue with a queued job is hidden in %s", at)
	}

	if view == "full" {
		if m.ViewBtn != "Compact" || !m.LanesShown || m.CompactShown {
			t.Errorf("full view in %s: button %q, lanes shown %v, compact shown %v", at, m.ViewBtn, m.LanesShown, m.CompactShown)
		}
		if m.Rows != small || m.Segs != 2*small {
			t.Errorf("flow in %s: %d rows and %d segments, want %d and %d", at, m.Rows, m.Segs, small, 2*small)
		}
		if !m.HoverOK {
			t.Errorf("hovering a segment did not highlight just its row in %s", at)
		}
		if !m.StaleOK {
			t.Errorf("offline mac-mini still shows its last-known figures in %s", at)
		}
		if !m.StatesOK {
			t.Errorf("getting ready, needs setup or asleep isn't shown with its dot, progress, fix and Wake button in %s", at)
		}
		if !m.SleepOK {
			t.Errorf("auto-sleep isn't on for flow, off for the zenbook, \"can't sleep\" with its reason on mac-studio and absent on local, in %s", at)
		}
		if !m.PausedOK {
			t.Errorf("stopped thinkpad isn't shown with its dot, stopped since, Use for jobs and no jobs, or flow has no Stop using right of Auto-sleep, in %s", at)
		}
		if !m.GPUOK {
			t.Errorf("flow's stats strip and drawer in %s don't show both its GPUs, the AMD one's model and target, and each card's capabilities as tags", at)
		}
		if !m.PowerOK {
			t.Errorf("thinkpad's Can't auto-sleep card isn't under its header with both problems, their fixes, Copy and Check again, in %s", at)
		}
	} else {
		if m.ViewBtn != "Full" || m.LanesShown || !m.CompactShown {
			t.Errorf("compact view in %s: button %q, lanes shown %v, compact shown %v", at, m.ViewBtn, m.LanesShown, m.CompactShown)
		}
		rows := strings.Join(m.CRows, ",")
		for _, want := range []string{"flow", "mac-studio", "zenbook", "thinkpad"} {
			if !strings.Contains(","+rows+",", ","+want+",") {
				t.Errorf("compact view in %s: no row for %s in %q", at, want, rows)
			}
		}
		for _, away := range []string{"mac-mini", "nuc", "macbook-air"} {
			if strings.Contains(","+rows+",", ","+away+",") {
				t.Errorf("compact view in %s: %s has a row, want it on the away line", at, away)
			}
		}
		if m.CFlowSegs != 2*small || m.CFlowCount != fmt.Sprintf("%d jobs", small) {
			t.Errorf("compact flow row in %s: %d segments and %q, want %d and \"%d jobs\"", at, m.CFlowSegs, m.CFlowCount, 2*small, small)
		}
		if m.CJobs != small+1 {
			t.Errorf("compact job list in %s: %d jobs, want %d", at, m.CJobs, small+1)
		}
		if len(m.Outside) > 0 {
			t.Errorf("compact view reaches past the right edge in %s: %q", at, m.Outside)
		}
		if !m.ExpandOK {
			t.Errorf("clicking a compact job row did not show its command and requester in %s", at)
		}
		if !m.CStatesOK {
			t.Errorf("compact view in %s doesn't show getting ready with progress, needs setup, asleep with Wake, offline since, or waiting for login", at)
		}
		if !m.CSleepOK {
			t.Errorf("compact view in %s doesn't show auto-sleep on for flow, off for the zenbook, can't sleep for mac-studio, and nothing for local", at)
		}
		if !m.CPausedOK {
			t.Errorf("compact view in %s doesn't show stopped thinkpad with its dot, stopped since, Use for jobs and Stopped, or Stop using right of Auto-sleep on flow", at)
		}
		if !m.CPowerOK {
			t.Errorf("compact view in %s doesn't show thinkpad's Can't auto-sleep card with both problems, their fixes, Copy and Check again", at)
		}
		if m.CTags != "here,browser|" {
			t.Errorf("compact job tags in %s: %q, want \"here,browser|\" (exceptions only)", at, m.CTags)
		}
	}
	// The queue: the room every machine lacks said once, each job only
	// what is its own, the canary's machine named once, and the worktree's
	// project instead of the worktree.
	q := m.Queue
	if q.Rooms != 1 || !strings.HasPrefix(q.RoomText, "Waiting for room: chalk: 0 of 4 cores free") || !strings.Contains(q.RoomText, "flow: 2 of 12 cores free") {
		t.Errorf("queue in %s: %d shared lines, %q, want one naming chalk and flow", at, q.Rooms, q.RoomText)
	}
	if q.SharedCards != 3 || q.SharedOwnWhy != 0 {
		t.Errorf("queue in %s: %d of 3 jobs waiting for the shared room, %d repeat it", at, q.SharedCards, q.SharedOwnWhy)
	}
	if n := strings.Count(q.Canary, "flow"); n != 1 || !strings.Contains(q.Canary, "waits for flow") || strings.Contains(q.Canary, "operator") {
		t.Errorf("canary in %s names flow %d times: %q", at, n, q.Canary)
	}
	if q.More {
		t.Errorf("queue in %s still says \"+N more\"", at)
	}
	if !strings.Contains(q.Worktree, "· takt") || strings.Contains(q.Worktree, "agent-ad88") {
		t.Errorf("worktree job in %s: %q, want the project takt, not the worktree", at, q.Worktree)
	}
	if strings.Contains(m.FullMeta, "amd64") || strings.Contains(m.FullMeta, "on:flow") || strings.Contains(m.FullMeta, "linux") {
		t.Errorf("flow's job row in %s repeats what the lane says: %q", at, m.FullMeta)
	}
	if view == "compact" {
		if q.Lines != 5 || q.Items != 5 || len(q.TallLines) > 0 {
			t.Errorf("compact queue in %s: %d lines of %d jobs, taller than one line: %q", at, q.Lines, q.Items, q.TallLines)
		}
		if !m.QExpandOK {
			t.Errorf("clicking a compact queue line in %s didn't show its requester, full reason and command", at)
		}
		if m.CRunMachine != "chalk" {
			t.Errorf("compact running job on the coordinator's machine in %s says %q, want chalk", at, m.CRunMachine)
		}
	} else if q.Lines != 0 || q.Items != 5 {
		t.Errorf("full queue in %s: %d cards, %d compact lines", at, q.Items, q.Lines)
	}
	if !m.CheckOK {
		t.Errorf("in %s, opening mac-studio's card and checking again after the fix didn't close it and show the Auto-sleep toggle", at)
	}
	if !m.CopyOK {
		t.Errorf("in %s, Copy didn't put thinkpad's suspend fix on the clipboard and say Copied", at)
	}
	if !failed && !t.Failed() {
		t.Logf("%s: OK (scrollWidth=%d <= innerWidth=%d)", at, m.ScrollWidth, m.InnerWidth)
	}
}
