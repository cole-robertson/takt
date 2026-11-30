package worker

import (
	"strconv"
	"strings"

	"takt.now/takt/internal/model"
)

// parseWMICards reads the name|PNPDeviceID|AdapterRAM lines winprobe_windows.go
// asks PowerShell for.
func parseWMICards(out string) []wmiCard {
	var rows []wmiCard
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(strings.TrimSpace(line), "|")
		if len(parts) != 3 {
			continue
		}
		ram, _ := strconv.ParseInt(parts[2], 10, 64)
		rows = append(rows, wmiCard{Name: parts[0], PNP: parts[1], RAM: ram})
	}
	return rows
}

// wmiCard is one Win32_VideoController.
type wmiCard struct {
	Name string `json:"name"`
	PNP  string `json:"pnp"`
	RAM  int64  `json:"ram"`
}

// wmiHostGPUs keeps the real cards (on PCI, from NVIDIA, AMD or Intel). An
// integrated card reports a small share of system memory as its own
// (AdapterRAM, which can't count past 4 GB anyway), so no memory figure is
// claimed for any of them.
func wmiHostGPUs(rows []wmiCard, smi bool) []hostGPU {
	var out []hostGPU
	for _, r := range rows {
		pnp := strings.ToUpper(r.PNP)
		if !strings.HasPrefix(pnp, `PCI\VEN_`) || len(pnp) < 12 {
			continue
		}
		vendor := gpuVendors[strings.ToLower(pnp[8:12])]
		if vendor == "" || (vendor == "nvidia" && smi) {
			continue
		}
		g := hostGPU{GPU: model.GPU{Vendor: vendor, Model: r.Name}}
		g.Shared = vendor != "nvidia" && r.RAM > 0 && r.RAM < 2<<30
		out = append(out, g)
	}
	return out
}
