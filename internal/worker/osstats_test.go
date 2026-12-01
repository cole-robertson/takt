package worker

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The Mac mini (M4, macOS 27.0.1), 2026-12-01: `ioreg -r -c
// IOBlockStorageDriver -d 1 -k Statistics` and `ioreg -r -c IOAccelerator -d 1`.
func TestMacIORegDiskAndGPU(t *testing.T) {
	r, w, ok := parseIORegBlockStorage(readFixture(t, "mac-ioreg-blockstorage.txt"))
	if !ok || r != 1276498870272 || w != 1350569635840 {
		t.Fatalf("disk bytes read %d written %d ok %v", r, w, ok)
	}
	if _, _, ok := parseIORegBlockStorage(""); ok {
		t.Fatal("no output read as disk bytes")
	}
	// Two disks: both count.
	two := `"Statistics" = {"Bytes (Read)"=100,"Bytes (Write)"=10}` + "\n" + `"Statistics" = {"Bytes (Write)"=5,"Bytes (Read)"=1}`
	if r, w, _ := parseIORegBlockStorage(two); r != 101 || w != 15 {
		t.Fatalf("two disks: %d %d", r, w)
	}

	accel := readFixture(t, "mac-ioreg-accelerator.txt")
	util, mem, ok := parseIORegAccelerator(accel)
	if !ok || util != 0 || mem != 404 { // idle, 423723008 bytes in use
		t.Fatalf("GPU util %d mem %d ok %v", util, mem, ok)
	}
	busy := strings.Replace(accel, `"Device Utilization %"=0`, `"Device Utilization %"=37`, 1)
	if util, _, _ := parseIORegAccelerator(busy); util != 37 {
		t.Fatalf("busy GPU read as %d%%", util)
	}
	if _, _, ok := parseIORegAccelerator("+-o IOService"); ok {
		t.Fatal("no PerformanceStatistics read as a GPU load")
	}
}

func TestDarwinPressure(t *testing.T) {
	// The Mac mini under a build: kern.memorystatus_vm_pressure_level 2,
	// kern.memorystatus_level 35.
	if name, note := darwinPressure(2, 35); name != "warn" || note != "macOS memory pressure, 35% of memory free" {
		t.Fatalf("%q %q", name, note)
	}
	for level, want := range map[int]string{1: "normal", 4: "critical", 0: "", 3: ""} {
		if got, _ := darwinPressure(level, 0); got != want {
			t.Errorf("level %d read as %q", level, got)
		}
	}
}

func TestWindowsPressure(t *testing.T) {
	// zenbook-windows: \Memory\Committed Bytes and \Memory\Commit Limit.
	level, note := windowsPressure(17012199424, 35561254912)
	if level != "normal" || note != "commit charge 47% of its limit (15.8 GB of 33.1 GB)" {
		t.Fatalf("%q %q", level, note)
	}
	if l, _ := windowsPressure(85, 100); l != "warn" {
		t.Fatal(l)
	}
	if l, _ := windowsPressure(95, 100); l != "critical" {
		t.Fatal(l)
	}
	if l, _ := windowsPressure(1, 0); l != "" {
		t.Fatal("no commit limit read as a pressure")
	}
}

// readGPUFixture reads testdata/win-gpu-counters.txt: engine instances with
// their running time, and each adapter's memory counters.
func readGPUFixture(t *testing.T) (engines map[string]uint64, mem map[uint64]gpuMemUse) {
	engines, mem = map[string]uint64{}, map[uint64]gpuMemUse{}
	for _, line := range strings.Split(readFixture(t, "win-gpu-counters.txt"), "\n") {
		f := strings.Split(line, "|")
		switch {
		case len(f) == 2:
			v, _ := strconv.ParseUint(f[1], 10, 64)
			engines[f[0]] = v
		case len(f) == 3:
			v, _ := strconv.ParseUint(f[2], 10, 64)
			luid, _, ok := parseLUID(f[1])
			if !ok {
				t.Fatalf("instance %q", f[1])
			}
			m := mem[luid]
			if f[0] == "dedicated usage" {
				m.Dedicated += v
			} else {
				m.Shared += v
			}
			mem[luid] = m
		}
	}
	return engines, mem
}

func TestGPUEngineInstances(t *testing.T) {
	luid, engine, ok := parseGPUEngine("pid_1052_luid_0x00000000_0x00012D03_phys_0_eng_0_engtype_3D")
	if !ok || luid != 0x12d03 || engine != "phys_0_eng_0" {
		t.Fatalf("%x %q %v", luid, engine, ok)
	}
	if _, engine, _ := parseGPUEngine("pid_10912_luid_0x00000001_0x00012d03_phys_0_eng_7_engtype_video codec engine"); engine != "phys_0_eng_7" {
		t.Fatal(engine)
	}
	if l, _, _ := parseGPUEngine("pid_1_luid_0x00000001_0x00000002_phys_0_eng_0_engtype_3D"); l != 1<<32|2 {
		t.Fatalf("high part: %x", l)
	}
	for _, bad := range []string{"_Total", "luid_0x00000000_0x00012d03_phys_0", "pid_1_luid_0xzz_0x1_phys_0_eng_0"} {
		if _, _, ok := parseGPUEngine(bad); ok {
			t.Errorf("%q read as an engine", bad)
		}
	}
}

func TestGPUEngineLoad(t *testing.T) {
	before, _ := readGPUFixture(t)
	if len(before) < 40 {
		t.Fatalf("fixture has %d engine instances", len(before))
	}
	// The zenbook was idle: nothing moved in 4.4 s, so every adapter with
	// engines that ran at all is known and at 0%.
	load := gpuEngineLoad(before, before, 4.4e7)
	if load[0x12d03] != 0 || load[0x14dca] != 0 || len(load) != 2 {
		t.Fatalf("idle load %v", load)
	}
	// One second later: the 890M's 3D engine ran 0.4 s for one process and
	// 0.2 s for another, its copy engine 0.1 s; a new process used it for
	// 0.1 s more; one that used it before has gone. The busiest engine sets
	// the load (70%), as in Task Manager.
	after := map[string]uint64{}
	for k, v := range before {
		after[k] = v
	}
	after["pid_1052_luid_0x00000000_0x00012d03_phys_0_eng_0_engtype_3d"] += 4e6
	after["pid_10912_luid_0x00000000_0x00012d03_phys_0_eng_0_engtype_3d"] += 2e6
	after["pid_10912_luid_0x00000000_0x00012d03_phys_0_eng_1_engtype_copy"] += 1e6
	after["pid_99999_luid_0x00000000_0x00012D03_phys_0_eng_0_engtype_3D"] = 1e6
	delete(after, "pid_11036_luid_0x00000000_0x00012d03_phys_0_eng_0_engtype_3d")
	load = gpuEngineLoad(before, after, 1e7)
	if load[0x12d03] != 70 || load[0x14dca] != 0 {
		t.Fatalf("load %v", load)
	}
	// Never past 100%, and nothing without an elapsed time.
	if load := gpuEngineLoad(before, after, 1e6); load[0x12d03] != 100 {
		t.Fatalf("load %v", load)
	}
	if gpuEngineLoad(before, after, 0) != nil {
		t.Fatal("a load with no time between readings")
	}
}

// The zenbook's Radeon 890M as Windows lists it (Win32_VideoController and
// the DirectX registry), with the counters above.
func TestWindowsGPULive(t *testing.T) {
	_, mem := readGPUFixture(t)
	dx := []dxAdapter{
		{Description: "Microsoft Basic Render Driver", LUID: 0x14dca, LastSeen: 134405527087035794},
		{Description: "AMD Radeon(TM) 890M Graphics", LUID: 0x12d03, DedicatedMB: 290, LastSeen: 134405527087035794},
		{Description: "AMD Radeon(TM) 890M Graphics", LUID: 0x9999, DedicatedMB: 290, LastSeen: 1}, // an old entry
	}
	rows := parseWMICards("AMD Radeon(TM) 890M Graphics|PCI\\VEN_1002&DEV_150E&SUBSYS_1DF31043&REV_C1\\4&35FE04F8&0&0041|536870912\r\n")
	gpus := wmiHostGPUs(rows, false)
	if len(gpus) != 1 || !gpus[0].Shared {
		t.Fatalf("%+v", gpus)
	}
	load := map[uint64]int{0x12d03: 12, 0x14dca: 0}

	// The first probe has nothing to compare with: memory, no load.
	applyWindowsGPULive(gpus, dx, load, false, mem)
	if g := gpus[0]; g.UtilKnown || g.MemUsedMB != 583 || g.MemMB != 0 {
		t.Fatalf("first probe %+v", g.GPU)
	}
	applyWindowsGPULive(gpus, dx, load, true, mem)
	if g := gpus[0]; !g.UtilKnown || g.UtilPct != 12 {
		t.Fatalf("%+v", g.GPU)
	}

	// A discrete card: its VRAM and what is used of it.
	disc := []hostGPU{{GPU: model.GPU{Vendor: "amd", Model: "AMD Radeon RX 7800 XT"}}}
	applyWindowsGPULive(disc, []dxAdapter{{Description: "AMD Radeon RX 7800 XT", LUID: 7, DedicatedMB: 16368}},
		map[uint64]int{7: 99}, true, map[uint64]gpuMemUse{7: {Dedicated: 2 << 30, Shared: 1 << 20}})
	if g := disc[0]; g.MemMB != 16368 || g.MemUsedMB != 2048 || g.UtilPct != 99 {
		t.Fatalf("%+v", g.GPU)
	}
	// nvidia-smi's figures win; a card DirectX doesn't list gets none.
	smi := []hostGPU{{GPU: model.GPU{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 3090", UtilPct: 5, UtilKnown: true}, SMI: true},
		{GPU: model.GPU{Vendor: "intel", Model: "Intel(R) Arc(TM) Graphics", Shared: true}}}
	applyWindowsGPULive(smi, dx, load, true, mem)
	if smi[0].UtilPct != 5 || smi[1].UtilKnown {
		t.Fatalf("%+v %+v", smi[0].GPU, smi[1].GPU)
	}
}

func TestWindowsNetBytes(t *testing.T) {
	// zenbook-windows' interfaces: its USB Ethernet card, the filter drivers
	// stacked on it (the same bytes again), a disconnected Wi-Fi card,
	// loopback and a Hyper-V switch.
	rows := []winIface{
		{Type: 6, Flags: 1, In: 5_000_000, Out: 700_000},     // Ethernet
		{Type: 6, Flags: 1 | 2, In: 5_000_000, Out: 700_000}, // Ethernet-WFP Native MAC Layer LightWeight Filter
		{Type: 71, Flags: 1, In: 1_000, Out: 2_000},          // Wi-Fi
		{Type: 24, Flags: 0, In: 9_999, Out: 9_999},          // Loopback Pseudo-Interface 1
		{Type: 6, Flags: 0, In: 5_000_000, Out: 700_000},     // vEthernet (Default Switch)
		{Type: 131, Flags: 0, In: 1, Out: 1},                 // a tunnel
	}
	rx, tx, ok := windowsNetBytes(rows)
	if !ok || rx != 5_001_000 || tx != 702_000 {
		t.Fatalf("rx %d tx %d ok %v", rx, tx, ok)
	}
	if _, _, ok := windowsNetBytes(rows[3:]); ok {
		t.Fatal("no network card read as bytes")
	}
}

// A rate needs two readings: the first probe, a counter that went
// backwards or one never read before give none, never a zero.
func TestRatesOnlyWhenMeasured(t *testing.T) {
	var tm model.MachineTelemetry
	prev := probeCounters{DiskReadB: 1000, DiskWriteB: 2000, NetRxB: 10, NetTxB: 20}
	cur := probeCounters{DiskReadB: 3000, DiskWriteB: 2000, NetRxB: 5, NetTxB: 40}
	diskRates(&tm, cur, prev, true, 2)
	netRates(&tm, cur, prev, true, 2)
	if !tm.DiskIOKnown || tm.DiskReadBPS != 1000 || tm.DiskWriteBPS != 0 {
		t.Fatalf("disk %+v", tm)
	}
	if tm.NetKnown {
		t.Fatalf("a counter that went backwards gave a rate: %+v", tm)
	}
	tm = model.MachineTelemetry{}
	diskRates(&tm, cur, probeCounters{}, true, 2) // after an upgrade: no disk bytes kept
	diskRates(&tm, cur, prev, false, 2)           // the first probe
	if tm.DiskIOKnown || tm.DiskReadBPS != 0 {
		t.Fatalf("%+v", tm)
	}
}
