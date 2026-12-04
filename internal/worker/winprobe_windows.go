package worker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows/registry"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// What a Windows machine reports beyond its numbers: what it still needs,
// its graphics cards, and whether it runs on a battery.

// forgetReadiness: a Windows machine reads what it needs on every probe.
func forgetReadiness() {}

// readiness is what a Windows machine needs before it takes Windows jobs:
// Git for Windows, which checks them out (a per-user install needs no
// administrator), with Windows VMs on, what they still need or how far its
// Windows image is, and with the Linux VM on, what WSL 2 still needs.
func readiness(m model.Machine) []model.ReadyItem {
	vms := append(append(windowsReadiness(), linuxVMReadiness()...), windowsIdleSleepNote()...)
	if m.HasFeature("git") {
		return vms
	}
	return append([]model.ReadyItem{{
		What:     "Git for Windows",
		Detail:   "not installed; Windows jobs are checked out with it",
		Fix:      gitship.InstallCommandFor("windows", ""),
		Blocking: true,
	}}, vms...)
}

// windowsHasBattery says whether this machine runs on a battery (a
// laptop): GetSystemPowerStatus's battery flag 128 means it has none.
func windowsHasBattery() bool {
	var st struct {
		ACLineStatus, BatteryFlag, BatteryLifePercent, SystemStatusFlag byte
		BatteryLifeTime, BatteryFullLifeTime                            uint32
	}
	r, _, _ := kernel32.NewProc("GetSystemPowerStatus").Call(uintptr(unsafe.Pointer(&st)))
	return r != 0 && st.BatteryFlag != 128 && st.BatteryFlag != 255
}

// windowsOnBattery says whether this machine runs on its battery now: it
// has one and isn't plugged in (ACLineStatus 0).
func windowsOnBattery() bool {
	var st struct {
		ACLineStatus, BatteryFlag, BatteryLifePercent, SystemStatusFlag byte
		BatteryLifeTime, BatteryFullLifeTime                            uint32
	}
	r, _, _ := kernel32.NewProc("GetSystemPowerStatus").Call(uintptr(unsafe.Pointer(&st)))
	return r != 0 && st.ACLineStatus == 0 && st.BatteryFlag != 128 && st.BatteryFlag != 255
}

// wmiGPUsTTL is how long the graphics cards Windows lists are reused: the
// query takes a second, and cards don't change while a machine runs.
const wmiGPUsTTL = 6 * time.Hour

// wmiGPUs are the machine's graphics cards as Windows lists them, except
// NVIDIA ones when nvidia-smi reports those (with live figures).
func wmiGPUs() []hostGPU {
	cache := filepath.Join(paths.DefaultCacheDir(), "gpus-windows.json")
	var rows []wmiCard
	if st, err := os.Stat(cache); err == nil && time.Since(st.ModTime()) < wmiGPUsTTL {
		if raw, err := os.ReadFile(cache); err == nil && json.Unmarshal(raw, &rows) == nil {
			return wmiHostGPUs(rows, hasNVIDIASMI())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"Get-CimInstance Win32_VideoController | ForEach-Object { $_.Name + '|' + $_.PNPDeviceID + '|' + $_.AdapterRAM }")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	rows = parseWMICards(string(out))
	if raw, err := json.Marshal(rows); err == nil {
		_ = os.MkdirAll(filepath.Dir(cache), 0o755)
		_ = os.WriteFile(cache, raw, 0o600)
	}
	return wmiHostGPUs(rows, hasNVIDIASMI())
}

func hasNVIDIASMI() bool {
	_, err := exec.LookPath("nvidia-smi")
	return err == nil
}

// windowsGPULive adds each card's load and memory in use, from the GPU
// performance counters, matched to the card by the DirectX adapter list.
// The load compares every engine's running time with the previous probe's,
// kept in a file, so the first probe after a restart has none.
func windowsGPULive(gpus []hostGPU) {
	if len(gpus) == 0 {
		return
	}
	s := readPerf()
	eng, ok := s.Values[pdhGPUEngineTime]
	if !ok {
		return
	}
	cur := gpuEngineState{TS: s.At.UnixMilli(), Engines: map[string]uint64{}}
	for inst, v := range eng {
		if v > 0 {
			cur.Engines[inst] = v
		}
	}
	prev := loadGPUEngineState()
	saveGPUEngineState(cur)
	dtMs := cur.TS - prev.TS
	known := prev.TS > 0 && dtMs >= 200 && dtMs <= 60_000
	load := gpuEngineLoad(prev.Engines, eng, float64(dtMs)*10_000)
	mem := map[uint64]gpuMemUse{}
	for inst, v := range s.Values[pdhGPUDedicated] {
		if luid, _, ok := parseLUID(inst); ok {
			m := mem[luid]
			m.Dedicated += v
			mem[luid] = m
		}
	}
	for inst, v := range s.Values[pdhGPUShared] {
		if luid, _, ok := parseLUID(inst); ok {
			m := mem[luid]
			m.Shared += v
			mem[luid] = m
		}
	}
	applyWindowsGPULive(gpus, directXAdapters(), load, known, mem)
}

// gpuEngineState is the engines' running time at the previous probe.
type gpuEngineState struct {
	TS      int64             `json:"ts"`
	Engines map[string]uint64 `json:"engines"`
}

func gpuEngineStatePath() string {
	return filepath.Join(paths.DefaultCacheDir(), "gpu-engines.json")
}

func loadGPUEngineState() gpuEngineState {
	var st gpuEngineState
	if raw, err := os.ReadFile(gpuEngineStatePath()); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

func saveGPUEngineState(st gpuEngineState) {
	p := gpuEngineStatePath()
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

// directXAdapters lists the adapters DirectX keeps in the registry; any
// user may read it.
func directXAdapters() []dxAdapter {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\DirectX`, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	names, _ := k.ReadSubKeyNames(-1)
	var out []dxAdapter
	for _, n := range names {
		sk, err := registry.OpenKey(k, n, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		desc, _, err1 := sk.GetStringValue("Description")
		luid, _, err2 := sk.GetIntegerValue("AdapterLuid")
		if err1 == nil && err2 == nil {
			a := dxAdapter{Description: desc, LUID: luid}
			if v, _, err := sk.GetIntegerValue("DedicatedVideoMemory"); err == nil {
				a.DedicatedMB = int(v >> 20)
			}
			a.LastSeen, _, _ = sk.GetIntegerValue("LastSeen")
			out = append(out, a)
		}
		sk.Close()
	}
	return out
}
