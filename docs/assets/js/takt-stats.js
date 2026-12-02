// The dashboard's stats strip, ported from internal/coord/dashboard.html
// (renderOmaStrip and the helpers it uses), driven by scripted telemetry.
// Keep the ported functions in step with the dashboard when it changes.
(function () {
  // ---- Ported from internal/coord/dashboard.html, unchanged ----
  const esc = (s) => String(s||'').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const fmtMem = (mb) => {
    if (!mb || mb <= 0) return '0M';
    return mb >= 1024 ? (mb/1024).toFixed(mb%1024===0?0:1) + 'G' : mb + 'M';
  };
  const fmtHHMM = (iso) => {
    if (!iso) return '';
    const d = new Date(iso);
    if (isNaN(d.getTime()) || d.getFullYear() < 2000) return '';
    return String(d.getHours()).padStart(2,'0') + ':' + String(d.getMinutes()).padStart(2,'0');
  };
  const expandedStats = new Set();
  const vmDiskShortPct = 15;
  function vmDiskPct(d) { return d.size_bytes ? Math.floor(d.free_bytes * 100 / d.size_bytes) : 100; }

  function fmtRate(bps) {
    if (!bps || bps < 1024) return `${Math.max(0, Math.round(bps || 0))} B/s`;
    if (bps < 1024 * 1024) return `${(bps / 1024).toFixed(0)} K/s`;
    if (bps < 1024 * 1024 * 1024) return `${(bps / (1024 * 1024)).toFixed(1)} M/s`;
    return `${(bps / (1024 * 1024 * 1024)).toFixed(1)} G/s`;
  }

  // OmaStats-style vertical bar history (2px bar + 1px gap, stacked bottom-to-top).
  function svgHistoryGraph(seriesList, colors, opts = {}) {
    const w = opts.width || 48;
    const h = opts.height || 22;
    const bw = opts.barWidth || 2;
    const gap = opts.gap || 1;
    const pitch = bw + gap;
    const cap = Math.max(1, Math.floor((w + gap) / pitch));
    const usable = Math.max(1, h - 1);
    let len = 0;
    for (const s of seriesList) if (s && s.length > len) len = s.length;
    let max = opts.ceiling || 0;
    if (!(max > 0)) {
      max = opts.floor || 1;
      for (let i = Math.max(0, len - cap); i < len; i++) {
        let sum = 0;
        for (const s of seriesList) sum += Number((s && s[i]) || 0);
        if (sum > max) max = sum;
      }
      max *= 1.06;
    }
    let rects = '';
    for (let b = 0; b < cap; b++) {
      const idx = len - cap + b;
      if (idx < 0) continue;
      const x = w - (cap - b) * pitch + gap;
      let y = h - 1;
      for (let c = 0; c < seriesList.length; c++) {
        const v = Number((seriesList[c] && seriesList[c][idx]) || 0);
        if (v <= 0) continue;
        const bh = Math.max(1, Math.min(usable, (v / max) * usable));
        rects += `<rect x="${x}" y="${(y - bh).toFixed(1)}" width="${bw}" height="${bh.toFixed(1)}" fill="${colors[c]}"/>`;
        y -= bh;
      }
    }
    rects += `<rect x="0" y="${h - 1}" width="${w}" height="1" fill="var(--oma-base)"/>`;
    return `<svg class="oma-graph" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" shape-rendering="crispEdges">${rects}</svg>`;
  }

  // OmaStats-style bidirectional mirror graph (up grows from midline up, down grows down).
  function svgMirrorGraph(upList, downList, upColor, downColor, opts = {}) {
    const w = opts.width || 48;
    const h = opts.height || 22;
    const bw = opts.barWidth || 2;
    const gap = opts.gap || 1;
    const pitch = bw + gap;
    const cap = Math.max(1, Math.floor((w + gap) / pitch));
    const mid = Math.floor(h / 2);
    const half = Math.max(1, mid - 1);
    const len = Math.max((upList || []).length, (downList || []).length);
    let peak = opts.floor || 10240;
    for (let i = Math.max(0, len - cap); i < len; i++) {
      peak = Math.max(peak, Number((upList && upList[i]) || 0), Number((downList && downList[i]) || 0));
    }
    peak *= 1.08;
    let rects = '';
    for (let b = 0; b < cap; b++) {
      const idx = len - cap + b;
      if (idx < 0) continue;
      const x = w - (cap - b) * pitch + gap;
      const uv = Number((upList && upList[idx]) || 0);
      if (uv > 0) {
        const bh = Math.max(1, Math.min(half, (uv / peak) * half));
        rects += `<rect x="${x}" y="${(mid - bh).toFixed(1)}" width="${bw}" height="${bh.toFixed(1)}" fill="${upColor}"/>`;
      }
      const dv = Number((downList && downList[idx]) || 0);
      if (dv > 0) {
        const bh = Math.max(1, Math.min(half, (dv / peak) * half));
        rects += `<rect x="${x}" y="${mid + 1}" width="${bw}" height="${bh.toFixed(1)}" fill="${downColor}"/>`;
      }
    }
    rects += `<rect x="0" y="${mid}" width="${w}" height="1" fill="var(--oma-base)"/>`;
    return `<svg class="oma-graph" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" shape-rendering="crispEdges">${rects}</svg>`;
  }

  function stackLbl(letters) {
    return `<span class="oma-stack">${letters.split('').map(c => `<span>${c}</span>`).join('')}</span>`;
  }

  const gpuVendors = { nvidia: 'NVIDIA', amd: 'AMD', intel: 'Intel', apple: 'Apple' };
  function gpuName(g) {
    const v = gpuVendors[g.vendor] || g.vendor || '';
    const model = g.model || 'GPU';
    return v && !model.toLowerCase().startsWith(v.toLowerCase()) ? `${v} ${model}` : model;
  }
  function gpuShort(g) {
    const v = gpuVendors[g.vendor] || '';
    const model = g.model || 'GPU';
    return v && model.toLowerCase().startsWith(v.toLowerCase() + ' ') ? model.slice(v.length + 1) : model;
  }
  function gpuLive(g) { return !!g.util_known || (!g.shared && (g.vendor === 'nvidia' || g.vendor === 'amd' || !g.vendor) && g.mem_mb > 0); }
  function gpuVram(g) {
    if (g.shared || !g.mem_mb) return g.mem_used_mb ? `${fmtMem(g.mem_used_mb)} in use` : 'shared memory';
    return g.mem_used_mb ? `${fmtMem(g.mem_used_mb)}/${fmtMem(g.mem_mb)}` : fmtMem(g.mem_mb);
  }
  function diskKnown(t) { return !!t.disk_io_known || (t.disk_read_bps || 0) > 0 || (t.disk_write_bps || 0) > 0; }
  function netKnown(t) { return !!t.net_known || (t.net_rx_bps || 0) > 0 || (t.net_tx_bps || 0) > 0; }
  function memPressure(m) {
    const t = m.telemetry || {};
    if (m.os === 'linux') {
      const v = m.mem_psi || 0;
      return { text: `pressure ${v.toFixed(1)}%`, cls: v >= 10 ? 'hot' : (v >= 4 ? 'warn' : ''), tip: `pressure ${v.toFixed(1)}% (time some tasks waited for memory)` };
    }
    if (!t.mem_pressure) return null;
    return {
      text: `pressure ${t.mem_pressure}`,
      cls: t.mem_pressure === 'critical' ? 'hot' : (t.mem_pressure === 'warn' ? 'warn' : ''),
      tip: `pressure ${t.mem_pressure}${t.mem_pressure_note ? ' (' + t.mem_pressure_note + ')' : ''}`,
    };
  }

  function renderOmaStrip(m) {
    const hist = m.history || [];
    const t = m.telemetry || {};
    const cpuU = hist.map(p => p.cpu_user || 0);
    const cpuS = hist.map(p => p.cpu_sys || 0);
    const memP = hist.map(p => p.mem_pct || 0);
    const gpuU = hist.map(p => p.gpu_util || 0);
    const dskR = hist.map(p => p.disk_r || 0);
    const dskW = hist.map(p => p.disk_w || 0);
    const netRx = hist.map(p => p.net_rx || 0);
    const netTx = hist.map(p => p.net_tx || 0);

    const usedMemMB = Math.max(0, (m.mem_total_mb || 0) - (m.mem_avail_mb || 0));
    const memPct = m.mem_total_mb ? Math.round(usedMemMB / m.mem_total_mb * 100) : 0;
    const pressure = memPressure(m);
    const cpuTot = Math.round(m.cpu_use_pct || 0);
    const loadStr = m.os === 'windows' ? '' : (m.load_1 || 0).toFixed(1);
    const isOpen = expandedStats.has(m.name);
    const asOf = !m.online ? fmtHHMM(m.last_probe_at) : '';
    const staleTag = !m.online ? `<span class="stale-tag">${asOf ? `as of ${esc(asOf)}` : 'last known'}</span>` : '';

    let html = staleTag + `
    <span class="oma-mod" title="CPU: ${cpuTot}% (${Math.round(t.cpu_user_pct||0)}% user, ${Math.round(t.cpu_sys_pct||0)}% system)${loadStr ? ' · load ' + loadStr : ''}">
      ${stackLbl('CPU')}
      ${svgHistoryGraph([cpuU, cpuS], ['var(--oma-s1)', 'var(--oma-s2)'], { ceiling: 100, width: 42, height: 22 })}
      <span class="oma-fig"><strong>${cpuTot}%</strong>${loadStr ? `<span class="sub">load ${loadStr}</span>` : ''}</span>
    </span>
    <span class="oma-sep"></span>
    <span class="oma-mod" title="Memory: ${fmtMem(usedMemMB)}/${fmtMem(m.mem_total_mb)} used (${fmtMem(m.mem_avail_mb)} free)${pressure ? ' · ' + esc(pressure.tip) : ''}">
      ${stackLbl('MEM')}
      ${svgHistoryGraph([memP], ['var(--oma-s1)'], { ceiling: 100, width: 42, height: 22 })}
      <span class="oma-fig ${pressure ? pressure.cls : ''}"><strong>${memPct}% · ${fmtMem(m.mem_avail_mb)} free</strong>${pressure ? `<span class="sub">${esc(pressure.text)}</span>` : ''}</span>
    </span>`;

    (m.gpus || []).forEach((g, i) => {
      const caps = (g.caps || []).join(' ');
      const tip = `GPU: ${gpuName(g)}${caps ? ' · ' + caps : ' · no job can use it yet'}`;
      html += `<span class="oma-sep"></span>`;
      if (!gpuLive(g)) {
        html += `
      <span class="oma-mod" title="${esc(tip)}">
        ${stackLbl('GPU')}
        <span class="oma-fig"><strong>${esc(caps || 'unused')}</strong><span class="sub">${esc(gpuShort(g))}</span></span>
      </span>`;
        return;
      }
      const vram = gpuVram(g);
      html += `
      <span class="oma-mod" title="${esc(tip)} · ${g.util_pct||0}% load · ${g.shared || !g.mem_mb ? 'memory' : 'VRAM'} ${vram}${g.temp_c ? ' · ' + g.temp_c + '°C' : ''}">
        ${stackLbl('GPU')}
        ${i === 0 ? svgHistoryGraph([gpuU], ['var(--oma-s3)'], { ceiling: 100, width: 36, height: 22 }) : ''}
        <span class="oma-fig"><strong>${g.util_pct||0}%${i > 0 ? ' · ' + esc(gpuShort(g)) : ''}</strong><span class="sub">${vram}${g.temp_c ? ' · ' + g.temp_c + '°' : ''}</span></span>
      </span>`;
    });

    const disk = diskKnown(t);
    html += `
    <span class="oma-sep"></span>
    <span class="oma-mod" title="${disk ? `Disk I/O: read ${fmtRate(t.disk_read_bps)} / write ${fmtRate(t.disk_write_bps)} · ` : ''}${m.free_disk_gb||0}G free">
      ${stackLbl('DSK')}
      ${disk ? svgMirrorGraph(dskR, dskW, 'var(--oma-s3)', 'var(--oma-s4)', { width: 36, height: 22, floor: 1024 * 512 }) : ''}
      <span class="oma-fig"><strong>${m.free_disk_gb||0}G free</strong>${disk ? `<span class="sub">R ${fmtRate(t.disk_read_bps)} · W ${fmtRate(t.disk_write_bps)}</span>` : ''}</span>
    </span>`;
    (m.vm_disks || []).forEach(d => {
      const pct = vmDiskPct(d);
      html += `
    <span class="oma-sep"></span>
    <span class="oma-mod" title="${esc(`${d.name}'s disk: ${fmtMem(Math.round(d.free_bytes / 1048576))} of ${fmtMem(Math.round(d.size_bytes / 1048576))} free at ${fmtHHMM(d.at)}`)}">
      ${stackLbl('VM')}
      <span class="oma-fig${pct < vmDiskShortPct ? ' warn' : ''}"><strong>${pct}% free</strong><span class="sub">${esc(d.name)}</span></span>
    </span>`;
    });
    if (netKnown(t)) html += `
    <span class="oma-sep"></span>
    <span class="oma-mod" title="Network: up ${fmtRate(t.net_tx_bps)} / down ${fmtRate(t.net_rx_bps)}">
      ${stackLbl('NET')}
      ${svgMirrorGraph(netTx, netRx, 'var(--oma-s2)', 'var(--oma-s1)', { width: 36, height: 22, floor: 10240 })}
      <span class="oma-fig"><strong>↓ ${fmtRate(t.net_rx_bps)}</strong><span class="sub">↑ ${fmtRate(t.net_tx_bps)}</span></span>
    </span>`;
    html += `
    <span class="oma-toggle">${isOpen ? 'Hide' : 'Stats'}</span>`;
    return html;
  }
  // ---- End of the ported code ----

  // Scripted telemetry. Each strip names a machine (data-machine, JSON) and
  // its lane's visible jobs add their load (data-load on a .job: JSON with
  // cpu %, mem MB, gpu %, vram MB, disk and net bytes/s). A sample is taken
  // every second, the dashboard's cadence, and the strip is drawn again.
  const CADENCE = 1000, KEEP = 90;
  const jitter = (v, f) => Math.max(0, v * (1 + (Math.random() - 0.5) * f));

  function sample(strip) {
    const m = strip._m;
    const lane = strip.closest('.tk-lane');
    let cpu = m.base.cpu, mem = m.base.mem, gpu = m.base.gpu || 0, vram = m.base.vram || 0;
    let dr = m.base.dr || 0, dw = m.base.dw || 0, rx = m.base.rx || 0, tx = m.base.tx || 0;
    lane.querySelectorAll('.job[data-load]').forEach(j => {
      if (!j.getClientRects().length) return;
      const l = JSON.parse(j.dataset.load);
      cpu += l.cpu || 0; mem += l.mem || 0; gpu += l.gpu || 0; vram += l.vram || 0;
      dr += l.dr || 0; dw += l.dw || 0; rx += l.rx || 0; tx += l.tx || 0;
    });
    cpu = Math.min(100, jitter(cpu, 0.25));
    const user = cpu * 0.82, sys = cpu - user;
    mem = Math.min(m.mem_total_mb, jitter(mem, 0.02));
    gpu = Math.min(100, jitter(gpu, 0.2));
    m.cpu_use_pct = cpu;
    m.load_1 = cpu / 100 * m.cores * 0.9;
    m.mem_avail_mb = Math.round(m.mem_total_mb - mem);
    m.mem_psi = 0;
    m.telemetry = {
      cpu_user_pct: user, cpu_sys_pct: sys, disk_io_known: true, net_known: true,
      disk_read_bps: jitter(dr, 0.6), disk_write_bps: jitter(dw, 0.6), net_rx_bps: jitter(rx, 0.5), net_tx_bps: jitter(tx, 0.5),
    };
    (m.gpus || []).forEach((g, i) => {
      if (i) return;
      g.util_pct = Math.round(gpu);
      g.mem_used_mb = Math.round(Math.min(g.mem_mb, 300 + jitter(vram, 0.05)));
      g.temp_c = Math.round(36 + gpu * 0.38);
    });
    m.history.push({
      cpu_user: user, cpu_sys: sys, mem_pct: (m.mem_total_mb - m.mem_avail_mb) / m.mem_total_mb * 100,
      gpu_util: gpu, disk_r: m.telemetry.disk_read_bps, disk_w: m.telemetry.disk_write_bps,
      net_rx: m.telemetry.net_rx_bps, net_tx: m.telemetry.net_tx_bps,
    });
    if (m.history.length > KEEP) m.history.shift();
    strip.innerHTML = renderOmaStrip(m);
  }

  function init(strip) {
    const m = JSON.parse(strip.dataset.machine);
    m.online = true;
    m.history = [];
    strip._m = m;
    // A machine that was already up has a history; one just woken starts empty.
    const warm = strip.dataset.warm !== undefined ? +strip.dataset.warm : 14;
    for (let i = 0; i < warm; i++) sample(strip);
    if (!warm) strip.innerHTML = '';
  }

  function tick() {
    document.querySelectorAll('.lane-stats[data-machine]').forEach(strip => {
      if (!strip._m) init(strip);
      if (!strip.getClientRects().length) {
        // Hidden (asleep, or its scene not showing): a woken machine starts over.
        if (strip.dataset.warm === '0') strip._m.history = [];
        return;
      }
      sample(strip);
    });
  }
  document.querySelectorAll('.lane-stats[data-machine]').forEach(init);
  // Draw at once when a strip appears, then on the dashboard's cadence.
  setInterval(tick, CADENCE);
  window.taktStatsNow = tick;
})();
