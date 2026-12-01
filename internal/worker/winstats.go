package worker

import (
	"fmt"
	"strconv"
	"strings"
)

// What a Windows machine's probe reads, without administrator rights and
// without installing anything: performance counters (PDH) for disk bytes,
// GPU engine time and GPU memory; the interface table for network bytes;
// the DirectX adapter list in the registry to tell which card a GPU counter
// belongs to; and GlobalMemoryStatusEx for the commit charge. The parsing
// lives here, apart from the system calls, so it is tested on every OS.

// Windows warns that it is low on memory when the commit charge (memory
// programs have been promised, in RAM or the page file) nears the commit
// limit, and allocations fail once it gets there. That is its pressure:
// warn from 80% of the limit, critical from 90%.
const (
	winCommitWarnPct     = 80
	winCommitCriticalPct = 90
)

// windowsPressure names the memory pressure for a commit charge of used
// bytes against a commit limit of limit bytes.
func windowsPressure(used, limit uint64) (level, note string) {
	if limit == 0 || used > limit {
		return "", ""
	}
	pct := int(used * 100 / limit)
	switch {
	case pct >= winCommitCriticalPct:
		level = "critical"
	case pct >= winCommitWarnPct:
		level = "warn"
	default:
		level = "normal"
	}
	return level, fmt.Sprintf("commit charge %d%% of its limit (%s of %s)", pct, fmtGiB(used), fmtGiB(limit))
}

func fmtGiB(b uint64) string { return fmt.Sprintf("%.1f GB", float64(b)/(1<<30)) }

// parseLUID reads the "luid_0x00000000_0x00012D03" part of a GPU counter
// instance: the adapter's LUID, high part first, as one number (the
// DirectX registry's AdapterLuid).
func parseLUID(name string) (luid uint64, rest string, ok bool) {
	lower := strings.ToLower(name)
	i := strings.Index(lower, "luid_0x")
	if i < 0 {
		return 0, "", false
	}
	parts := strings.SplitN(lower[i+len("luid_"):], "_", 3)
	if len(parts) < 2 {
		return 0, "", false
	}
	hi, err1 := strconv.ParseUint(strings.TrimPrefix(parts[0], "0x"), 16, 32)
	lo, err2 := strconv.ParseUint(strings.TrimPrefix(parts[1], "0x"), 16, 32)
	if err1 != nil || err2 != nil {
		return 0, "", false
	}
	if len(parts) == 3 {
		rest = parts[2]
	}
	return hi<<32 | lo, rest, true
}

// parseGPUEngine reads a "\GPU Engine(*)" instance,
// "pid_1052_luid_0x00000000_0x00012D03_phys_0_eng_0_engtype_3D": the
// adapter and which of its engines ("phys_0_eng_0"). Every process that
// used an engine has an instance of its own.
func parseGPUEngine(instance string) (luid uint64, engine string, ok bool) {
	luid, rest, ok := parseLUID(instance)
	if !ok || !strings.HasPrefix(rest, "phys_") {
		return 0, "", false
	}
	if i := strings.Index(rest, "_engtype_"); i >= 0 {
		rest = rest[:i]
	}
	if !strings.Contains(rest, "_eng_") {
		return 0, "", false
	}
	return luid, rest, true
}

// gpuEngineLoad is each adapter's load between two readings of every
// engine instance's running time (in 100 ns, cumulative), elapsed100ns
// apart: the busiest engine's share of the time, as Task Manager shows a
// GPU's load. An instance missing from prev started since, so all its time
// counts; one missing from cur ended, and its last moments are lost.
func gpuEngineLoad(prev, cur map[string]uint64, elapsed100ns float64) map[uint64]int {
	if elapsed100ns <= 0 {
		return nil
	}
	type key struct {
		luid   uint64
		engine string
	}
	busy := map[key]uint64{}
	adapters := map[uint64]bool{}
	for inst, v := range cur {
		luid, engine, ok := parseGPUEngine(inst)
		if !ok {
			continue
		}
		adapters[luid] = true
		if p := prev[inst]; v > p {
			busy[key{luid, engine}] += v - p
		}
	}
	load := map[uint64]int{}
	for luid := range adapters {
		load[luid] = 0
	}
	for k, b := range busy {
		pct := int(float64(b)/elapsed100ns*100 + 0.5)
		load[k.luid] = max(load[k.luid], min(pct, 100))
	}
	return load
}

// winIface is one row of the interface table (GetIfTable2) the network
// rate is summed from.
type winIface struct {
	Type      uint32 // IF_TYPE_*: 6 Ethernet, 71 Wi-Fi
	Flags     uint8  // InterfaceAndOperStatusFlags: 1 hardware, 2 filter
	In, Out   uint64 // octets since the interface started
	Connected bool
}

// windowsNetBytes sums the bytes the machine's own network cards moved:
// physical Ethernet and Wi-Fi, never the filter drivers stacked on them
// (each repeats its card's bytes), virtual switches, loopback or tunnels.
func windowsNetBytes(rows []winIface) (rx, tx uint64, ok bool) {
	const hardware, filter = 1, 2
	for _, r := range rows {
		if r.Flags&hardware == 0 || r.Flags&filter != 0 || (r.Type != 6 && r.Type != 71) {
			continue
		}
		rx += r.In
		tx += r.Out
		ok = true
	}
	return rx, tx, ok
}

// dxAdapter is one graphics adapter as DirectX lists it in the registry
// (HKLM\SOFTWARE\Microsoft\DirectX\{id}): the bridge from a GPU counter's
// LUID to the card Windows names.
type dxAdapter struct {
	Description string
	LUID        uint64
	DedicatedMB int
	LastSeen    uint64
}

// matchDXAdapter finds the card named name, the most recently seen one
// when an old entry for the same card is still there.
func matchDXAdapter(name string, dx []dxAdapter) (dxAdapter, bool) {
	var best dxAdapter
	found := false
	for _, a := range dx {
		if !strings.EqualFold(strings.TrimSpace(a.Description), strings.TrimSpace(name)) {
			continue
		}
		if !found || a.LastSeen > best.LastSeen {
			best, found = a, true
		}
	}
	return best, found
}

// gpuMemUse is an adapter's memory in use, from "\GPU Adapter Memory(*)".
type gpuMemUse struct{ Dedicated, Shared uint64 }

// applyWindowsGPULive puts each card's live figures on it: its load when
// loadKnown (two readings to compare), the memory in use, and a discrete
// card's VRAM. Cards nvidia-smi reports already have theirs.
func applyWindowsGPULive(gpus []hostGPU, dx []dxAdapter, load map[uint64]int, loadKnown bool, mem map[uint64]gpuMemUse) {
	for i := range gpus {
		g := &gpus[i]
		if g.SMI {
			continue
		}
		a, ok := matchDXAdapter(g.Model, dx)
		if !ok {
			continue
		}
		if l, ok := load[a.LUID]; ok && loadKnown {
			g.UtilPct, g.UtilKnown = l, true
		}
		m, haveMem := mem[a.LUID]
		if g.Shared {
			if haveMem {
				g.MemUsedMB = int((m.Dedicated + m.Shared) >> 20)
			}
			continue
		}
		if a.DedicatedMB > 0 {
			g.MemMB = a.DedicatedMB
		}
		if haveMem {
			g.MemUsedMB = int(m.Dedicated >> 20)
		}
	}
}
