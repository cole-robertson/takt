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

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// What a Windows machine reports beyond its numbers: what it still needs,
// its graphics cards, and whether it runs on a battery.

// readiness is what a Windows machine needs before it takes Windows jobs:
// Git for Windows, which checks them out. A per-user install needs no
// administrator.
func readiness(m model.Machine) []model.ReadyItem {
	if m.HasFeature("git") {
		return nil
	}
	return []model.ReadyItem{{
		What:     "Git for Windows",
		Detail:   "not installed; Windows jobs are checked out with it",
		Fix:      "winget install --id Git.Git -e --scope user",
		Blocking: true,
	}}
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
