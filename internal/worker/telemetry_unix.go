//go:build !windows

package worker

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"takt.now/takt/internal/model"
)

type probeCounters struct {
	Timestamp  int64    `json:"ts"`
	CPUUser    uint64   `json:"cpu_user"`
	CPUSys     uint64   `json:"cpu_sys"`
	CPUIdle    uint64   `json:"cpu_idle"`
	CPUTotal   uint64   `json:"cpu_total"`
	CoreTotal  []uint64 `json:"core_total,omitempty"`
	CoreIdle   []uint64 `json:"core_idle,omitempty"`
	DiskReadB  uint64   `json:"disk_read_b"`
	DiskWriteB uint64   `json:"disk_write_b"`
	NetRxB     uint64   `json:"net_rx_b"`
	NetTxB     uint64   `json:"net_tx_b"`
}

var counterMu sync.Mutex

func countersPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "takt-probe-counters.json")
	}
	return filepath.Join(home, ".cache", "takt", "probe-counters.json")
}

func loadCounters() probeCounters {
	var c probeCounters
	data, err := os.ReadFile(countersPath())
	if err != nil {
		return c
	}
	_ = json.Unmarshal(data, &c)
	return c
}

func saveCounters(c probeCounters) {
	p := countersPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if data, err := json.Marshal(c); err == nil {
		tmp := p + ".tmp"
		if os.WriteFile(tmp, data, 0o600) == nil {
			_ = os.Rename(tmp, p)
		}
	}
}

func probePkgManager() string {
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("brew"); err == nil {
			return "brew"
		}
		if _, err := os.Stat("/opt/homebrew/bin/brew"); err == nil {
			return "brew"
		}
		return "brew"
	}
	for _, mgr := range []struct {
		bin  string
		name string
	}{
		{"pacman", "pacman"},
		{"apt-get", "apt"},
		{"dnf", "dnf"},
		{"brew", "brew"},
	} {
		if _, err := exec.LookPath(mgr.bin); err == nil {
			return mgr.name
		}
	}
	return ""
}

// probeTelemetry collects OmaStats-grade machine telemetry (Linux & macOS).
func probeTelemetry(memTotalMB, memAvailMB int, gpus []model.GPU) *model.MachineTelemetry {
	t := &model.MachineTelemetry{}
	now := time.Now().UnixMilli()

	counterMu.Lock()
	prev := loadCounters()
	cur := probeCounters{Timestamp: now}
	dtSec := float64(now-prev.Timestamp) / 1000.0
	validDelta := prev.Timestamp > 0 && dtSec >= 0.2 && dtSec <= 60.0

	if runtime.GOOS == "linux" {
		probeLinuxCPU(t, &cur, prev, validDelta)
		probeLinuxLoadUptime(t)
		probeLinuxMem(t)
		probeLinuxDiskNet(t, &cur, prev, validDelta, dtSec)
		probeLinuxSensors(t, gpus)
	} else if runtime.GOOS == "darwin" {
		probeDarwinCPUAndLoad(t)
		probeDarwinMem(t, memTotalMB, memAvailMB)
		probeDarwinDiskNet(t, &cur, prev, validDelta, dtSec)
	}

	saveCounters(cur)
	counterMu.Unlock()

	t.DiskTotalGB = probeTotalDiskGB()
	t.TopCPU, t.TopMem = probeTopProcesses(runtime.NumCPU())
	return t
}

func probeTotalDiskGB() int {
	var st syscall.Statfs_t
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/"
	}
	if err := syscall.Statfs(home, &st); err != nil {
		return 0
	}
	return int((uint64(st.Blocks) * uint64(st.Bsize)) / (1024 * 1024 * 1024))
}

func probeLinuxCPU(t *model.MachineTelemetry, cur *probeCounters, prev probeCounters, validDelta bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "cpu ") {
			fields := strings.Fields(line)[1:]
			var user, nice, sys, idle, iowait, irq, softirq, steal uint64
			vals := []*uint64{&user, &nice, &sys, &idle, &iowait, &irq, &softirq, &steal}
			for i := 0; i < len(fields) && i < len(vals); i++ {
				*vals[i], _ = strconv.ParseUint(fields[i], 10, 64)
			}
			cur.CPUUser = user + nice
			cur.CPUSys = sys + irq + softirq + steal
			cur.CPUIdle = idle + iowait
			cur.CPUTotal = cur.CPUUser + cur.CPUSys + cur.CPUIdle
			if validDelta && cur.CPUTotal > prev.CPUTotal {
				dt := float64(cur.CPUTotal - prev.CPUTotal)
				t.CPUUserPct = clampPct(float64(cur.CPUUser-prev.CPUUser) / dt * 100.0)
				t.CPUSysPct = clampPct(float64(cur.CPUSys-prev.CPUSys) / dt * 100.0)
			}
		} else if strings.HasPrefix(line, "cpu") && len(line) > 3 && line[3] >= '0' && line[3] <= '9' {
			fields := strings.Fields(line)[1:]
			var total, idle uint64
			for i, f := range fields {
				v, _ := strconv.ParseUint(f, 10, 64)
				total += v
				if i == 3 || i == 4 {
					idle += v
				}
			}
			cur.CoreTotal = append(cur.CoreTotal, total)
			cur.CoreIdle = append(cur.CoreIdle, idle)
		}
	}
	if validDelta && len(cur.CoreTotal) == len(prev.CoreTotal) && len(cur.CoreTotal) > 0 {
		t.PerCorePct = make([]float64, len(cur.CoreTotal))
		for i := range cur.CoreTotal {
			dt := float64(cur.CoreTotal[i] - prev.CoreTotal[i])
			if dt > 0 {
				di := float64(cur.CoreIdle[i] - prev.CoreIdle[i])
				t.PerCorePct[i] = math.Round(clampPct((dt-di)/dt*100.0)*10) / 10
			}
		}
	}
}

func probeLinuxLoadUptime(t *model.MachineTelemetry) {
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 3 {
			t.Load1, _ = strconv.ParseFloat(fields[0], 64)
			t.Load5, _ = strconv.ParseFloat(fields[1], 64)
			t.Load15, _ = strconv.ParseFloat(fields[2], 64)
		}
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 1 {
			if up, err := strconv.ParseFloat(fields[0], 64); err == nil {
				t.UptimeSec = int64(up)
			}
		}
	}
}

func probeLinuxMem(t *model.MachineTelemetry) {
	var total, free, buffers, cached, sReclaimable, swapTotal, swapFree int
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			kb, _ := strconv.Atoi(fields[1])
			switch fields[0] {
			case "MemTotal:":
				total = kb / 1024
			case "MemFree:":
				free = kb / 1024
			case "Buffers:":
				buffers = kb / 1024
			case "Cached:":
				cached = kb / 1024
			case "SReclaimable:":
				sReclaimable = kb / 1024
			case "SwapTotal:":
				swapTotal = kb / 1024
			case "SwapFree:":
				swapFree = kb / 1024
			}
		}
	}
	t.MemCachedMB = buffers + cached + sReclaimable
	t.MemFreeMB = free
	t.MemAppsMB = total - free - t.MemCachedMB
	if t.MemAppsMB < 0 {
		t.MemAppsMB = 0
	}
	t.SwapTotalMB = swapTotal
	t.SwapUsedMB = swapTotal - swapFree
	if t.SwapUsedMB < 0 {
		t.SwapUsedMB = 0
	}
	if data, err := os.ReadFile("/proc/pressure/memory"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "full ") {
				for _, tok := range strings.Fields(line) {
					if strings.HasPrefix(tok, "avg10=") {
						t.MemPSIFull, _ = strconv.ParseFloat(strings.TrimPrefix(tok, "avg10="), 64)
					}
				}
			}
		}
	}
}

func isPhysicalBlockDevice(name string) bool {
	if strings.HasPrefix(name, "nvme") {
		return strings.Contains(name, "n") && !strings.Contains(name, "p")
	}
	if strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "vd") || strings.HasPrefix(name, "hd") {
		last := name[len(name)-1]
		return last < '0' || last > '9'
	}
	return false
}

func probeLinuxDiskNet(t *model.MachineTelemetry, cur *probeCounters, prev probeCounters, validDelta bool, dtSec float64) {
	if data, err := os.ReadFile("/proc/diskstats"); err == nil {
		var rSec, wSec uint64
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			if !isPhysicalBlockDevice(fields[2]) {
				continue
			}
			rs, _ := strconv.ParseUint(fields[5], 10, 64)
			ws, _ := strconv.ParseUint(fields[9], 10, 64)
			rSec += rs
			wSec += ws
		}
		cur.DiskReadB = rSec * 512
		cur.DiskWriteB = wSec * 512
		if validDelta && cur.DiskReadB >= prev.DiskReadB && cur.DiskWriteB >= prev.DiskWriteB {
			t.DiskReadBPS = int64(float64(cur.DiskReadB-prev.DiskReadB) / dtSec)
			t.DiskWriteBPS = int64(float64(cur.DiskWriteB-prev.DiskWriteB) / dtSec)
		}
	}
	if data, err := os.ReadFile("/proc/net/dev"); err == nil {
		var rx, tx uint64
		for _, line := range strings.Split(string(data), "\n")[2:] {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) != 2 {
				continue
			}
			iface := strings.TrimSpace(parts[0])
			if iface == "lo" || strings.HasPrefix(iface, "docker") || strings.HasPrefix(iface, "br-") || strings.HasPrefix(iface, "veth") || strings.HasPrefix(iface, "virbr") {
				continue
			}
			fields := strings.Fields(parts[1])
			if len(fields) < 9 {
				continue
			}
			r, _ := strconv.ParseUint(fields[0], 10, 64)
			w, _ := strconv.ParseUint(fields[8], 10, 64)
			rx += r
			tx += w
		}
		cur.NetRxB = rx
		cur.NetTxB = tx
		if validDelta && cur.NetRxB >= prev.NetRxB && cur.NetTxB >= prev.NetTxB {
			t.NetRxBPS = int64(float64(cur.NetRxB-prev.NetRxB) / dtSec)
			t.NetTxBPS = int64(float64(cur.NetTxB-prev.NetTxB) / dtSec)
		}
	}
}

func probeLinuxSensors(t *model.MachineTelemetry, gpus []model.GPU) {
	hwmons, _ := filepath.Glob("/sys/class/hwmon/hwmon*")
	var temps []model.SensorReading
	var fans []model.SensorReading
	for _, dir := range hwmons {
		chipBytes, _ := os.ReadFile(filepath.Join(dir, "name"))
		chip := strings.TrimSpace(string(chipBytes))
		if chip == "" {
			continue
		}
		// Temperatures
		tempInputs, _ := filepath.Glob(filepath.Join(dir, "temp*_input"))
		for _, inp := range tempInputs {
			raw, err := os.ReadFile(inp)
			if err != nil {
				continue
			}
			mc, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
			if err != nil || mc <= 0 || mc > 150000 {
				continue
			}
			labelPath := strings.TrimSuffix(inp, "_input") + "_label"
			label := chip
			if lb, err := os.ReadFile(labelPath); err == nil && strings.TrimSpace(string(lb)) != "" {
				label = strings.TrimSpace(string(lb))
			} else if chip == "k10temp" || chip == "coretemp" || chip == "zenpower" {
				label = "CPU"
			} else if chip == "nvme" {
				label = "NVMe"
			}
			temps = append(temps, model.SensorReading{
				Name:  label,
				Kind:  "temp",
				Value: math.Round(mc/100.0) / 10.0,
				Unit:  "°C",
			})
		}
		// Fans
		fanInputs, _ := filepath.Glob(filepath.Join(dir, "fan*_input"))
		for _, inp := range fanInputs {
			raw, err := os.ReadFile(inp)
			if err != nil {
				continue
			}
			rpm, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
			if err != nil || rpm <= 0 {
				continue
			}
			labelPath := strings.TrimSuffix(inp, "_input") + "_label"
			label := "Fan"
			if lb, err := os.ReadFile(labelPath); err == nil && strings.TrimSpace(string(lb)) != "" {
				label = strings.TrimSpace(string(lb))
			}
			fans = append(fans, model.SensorReading{
				Name:  label,
				Kind:  "fan",
				Value: rpm,
				Unit:  "rpm",
			})
		}
	}
	// Include NVIDIA GPU sensors from probeGPUs
	for _, g := range gpus {
		if g.TempC > 0 {
			temps = append(temps, model.SensorReading{Name: "GPU", Kind: "temp", Value: float64(g.TempC), Unit: "°C"})
		}
		if g.PowerW > 0 {
			t.Sensors = append(t.Sensors, model.SensorReading{Name: "GPU Power", Kind: "power", Value: float64(g.PowerW), Unit: "W"})
		}
		if g.FanPct > 0 {
			fans = append(fans, model.SensorReading{Name: "GPU Fan", Kind: "fan", Value: float64(g.FanPct), Unit: "%"})
		}
	}
	if len(temps) > 8 {
		temps = temps[:8]
	}
	if len(fans) > 4 {
		fans = fans[:4]
	}
	t.Sensors = append(t.Sensors, temps...)
	t.Sensors = append(t.Sensors, fans...)
}

func probeDarwinCPUAndLoad(t *model.MachineTelemetry) {
	if l1, l5, l15, ok := sysctlLoadAvg(); ok {
		t.Load1 = math.Round(l1*100) / 100
		t.Load5 = math.Round(l5*100) / 100
		t.Load15 = math.Round(l15*100) / 100
	}
	if boot, ok := sysctlBootTime(); ok {
		t.UptimeSec = time.Now().Unix() - boot.Unix()
	}
	if rows, err := psSnapshot(); err == nil {
		var sum float64
		for _, r := range rows {
			sum += r.CPUPct
		}
		if cores := float64(runtime.NumCPU()); cores > 0 {
			total := clampPct(sum / cores)
			t.CPUUserPct = math.Round(total*0.8*10) / 10
			t.CPUSysPct = math.Round(total*0.2*10) / 10
		}
	}
}

func probeDarwinMem(t *model.MachineTelemetry, memTotalMB, memAvailMB int) {
	if memTotalMB > 0 {
		used := memTotalMB - memAvailMB
		if used < 0 {
			used = 0
		}
		t.MemAppsMB = used
		t.MemFreeMB = memAvailMB
	}
	if total, used, ok := sysctlSwapMB(); ok {
		t.SwapTotalMB = total
		t.SwapUsedMB = used
	}
}

func probeDarwinDiskNet(t *model.MachineTelemetry, cur *probeCounters, prev probeCounters, validDelta bool, dtSec float64) {
	if out, err := liveOutput("netstat", "-ibn"); err == nil {
		var rx, tx uint64
		seen := map[string]bool{}
		for _, line := range strings.Split(string(out), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			iface := fields[0]
			if !strings.HasPrefix(iface, "en") || seen[iface] || !strings.HasPrefix(fields[2], "<Link#") {
				continue
			}
			seen[iface] = true
			r, _ := strconv.ParseUint(fields[6], 10, 64)
			w, _ := strconv.ParseUint(fields[9], 10, 64)
			rx += r
			tx += w
		}
		cur.NetRxB = rx
		cur.NetTxB = tx
		if validDelta && cur.NetRxB >= prev.NetRxB && cur.NetTxB >= prev.NetTxB {
			t.NetRxBPS = int64(float64(cur.NetRxB-prev.NetRxB) / dtSec)
			t.NetTxBPS = int64(float64(cur.NetTxB-prev.NetTxB) / dtSec)
		}
	}
}

func probeTopProcesses(cores int) (topCPU, topMem []model.ProcStat) {
	rows, err := psSnapshot()
	if err != nil {
		return nil, nil
	}
	if cores <= 0 {
		cores = 1
	}
	type agg struct {
		count int
		cpu   float64
		rssKB int64
	}
	byName := map[string]*agg{}
	for _, r := range rows {
		name := filepath.Base(r.Comm)
		if name == "" || name == "ps" || strings.HasPrefix(name, "[") {
			continue
		}
		a := byName[name]
		if a == nil {
			a = &agg{}
			byName[name] = a
		}
		a.count++
		a.cpu += r.CPUPct / float64(cores)
		a.rssKB += r.RSSKB
	}
	var all []model.ProcStat
	for name, a := range byName {
		all = append(all, model.ProcStat{
			Name:   name,
			Count:  a.count,
			CPUPct: math.Round(a.cpu*10) / 10,
			MemMB:  int(a.rssKB / 1024),
		})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CPUPct > all[j].CPUPct })
	for i := 0; i < len(all) && i < 5; i++ {
		if all[i].CPUPct >= 0.2 {
			topCPU = append(topCPU, all[i])
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].MemMB > all[j].MemMB })
	for i := 0; i < len(all) && i < 5; i++ {
		if all[i].MemMB > 0 {
			topMem = append(topMem, all[i])
		}
	}
	return topCPU, topMem
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
