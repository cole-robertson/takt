package worker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

const fakePCIIDs = `# a slice of pci.ids
1002  Advanced Micro Devices, Inc. [AMD/ATI]
	67df  Ellesmere [Radeon RX 470/480/570/570X/580/580X/590]
		1458 22f0  Radeon RX 570
		1043 04fb  Radeon RX 480
	744c  Navi 31 [Radeon RX 7900 XT/7900 XTX/7900 GRE/7900M]
		1002 0e3b  Radeon RX 7900 XTX
	744d  Something else
10de  NVIDIA Corporation
	2204  GA102 [GeForce RTX 3090]
		1462 3881  MSI RTX 3090 VENTUS 3X OC
8086  Intel Corporation
	46a6  Alder Lake-P GT2 [Iris Xe Graphics]
`

// fakeCard writes a /sys/class/drm/cardN with its device's uevent and
// render node, and the /dev/dri node it names.
func fakeCard(t *testing.T, root, card, uevent string, render string, files map[string]string) string {
	t.Helper()
	dev := filepath.Join(root, "sys/class/drm", card, "device")
	must(t, os.MkdirAll(filepath.Join(dev, "drm", card), 0o755))
	must(t, os.WriteFile(filepath.Join(dev, "uevent"), []byte(uevent), 0o644))
	if render != "" {
		must(t, os.MkdirAll(filepath.Join(dev, "drm", render), 0o755))
		must(t, os.MkdirAll(filepath.Join(root, "dev/dri"), 0o755))
		must(t, os.WriteFile(filepath.Join(root, "dev/dri", render), nil, 0o644))
	}
	for name, body := range files {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(dev, name)), 0o755))
		must(t, os.WriteFile(filepath.Join(dev, name), []byte(body), 0o644))
	}
	return dev
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func kfdNode(t *testing.T, root, n, props string) {
	t.Helper()
	dir := filepath.Join(root, "sys/class/kfd/kfd/topology/nodes", n)
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "properties"), []byte(props), 0o644))
}

// fakeFleet is a tree with workstation's RTX 3090, gpubox's RX 570 (Polaris, with
// /dev/kfd but gfx803), a Navi 31 ROCm supports, an Intel iGPU, a simple
// framebuffer and a virtio card, and a card passed to a VM.
func fakeFleet(t *testing.T) (gpuHost, string) {
	root := t.TempDir()
	ids := filepath.Join(root, "pci.ids")
	must(t, os.WriteFile(ids, []byte(fakePCIIDs), 0o644))
	fakeCard(t, root, "card1", "DRIVER=nvidia\nPCI_CLASS=30000\nPCI_ID=10DE:2204\nPCI_SUBSYS_ID=1462:3882\nPCI_SLOT_NAME=0000:01:00.0\n", "renderD128", nil)
	fakeCard(t, root, "card2", "DRIVER=amdgpu\nPCI_CLASS=30000\nPCI_ID=1002:67DF\nPCI_SUBSYS_ID=1458:22F0\nPCI_SLOT_NAME=0000:03:00.0\n", "renderD129", map[string]string{
		"mem_info_vram_total":         "4294967296",
		"mem_info_vram_used":          "986046464",
		"gpu_busy_percent":            "17",
		"hwmon/hwmon3/temp1_input":    "48000",
		"hwmon/hwmon3/power1_average": "35000000",
	})
	fakeCard(t, root, "card3", "DRIVER=amdgpu\nPCI_CLASS=38000\nPCI_ID=1002:744C\nPCI_SUBSYS_ID=1002:0E3B\nPCI_SLOT_NAME=0000:04:00.0\n", "renderD130", map[string]string{
		"mem_info_vram_total": "25753026560",
	})
	fakeCard(t, root, "card0", "DRIVER=i915\nPCI_CLASS=30000\nPCI_ID=8086:46A6\nPCI_SUBSYS_ID=1043:1E5C\nPCI_SLOT_NAME=0000:00:02.0\n", "renderD131", nil)
	fakeCard(t, root, "card4", "DRIVER=simple-framebuffer\n", "", nil)
	fakeCard(t, root, "card5", "DRIVER=virtio-pci\nPCI_CLASS=30000\nPCI_ID=1AF4:1050\nPCI_SLOT_NAME=0000:00:05.0\n", "renderD132", nil)
	fakeCard(t, root, "card6", "DRIVER=vfio-pci\nPCI_CLASS=30000\nPCI_ID=10DE:2204\nPCI_SLOT_NAME=0000:05:00.0\n", "", nil)
	// A connector entry is not a card.
	must(t, os.MkdirAll(filepath.Join(root, "sys/class/drm/card1-DP-1"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "dev/kfd"), nil, 0o644))
	kfdNode(t, root, "0", "cpu_cores_count 12\ngfx_target_version 0\ndrm_render_minor 0\n")
	kfdNode(t, root, "1", "gfx_target_version 80003\ndrm_render_minor 129\n")
	kfdNode(t, root, "2", "gfx_target_version 110000\ndrm_render_minor 130\n")
	return gpuHost{root: root, pciIDs: []string{ids}, vaDriver: func(n string) bool { return n == "radeonsi" || n == "iHD" }}, root
}

func TestDetectGPUsFromSysfs(t *testing.T) {
	h, _ := fakeFleet(t)
	gpus := h.detect()
	if len(gpus) != 4 {
		t.Fatalf("want the NVIDIA, two AMD and the Intel card, got %d: %+v", len(gpus), gpus)
	}
	nv, rx570, navi, intel := gpus[0], gpus[1], gpus[2], gpus[3]
	if intel.Vendor != "intel" || intel.Model != "Intel Iris Xe Graphics" || !intel.Shared || intel.MemMB != 0 || intel.RenderNode != "/dev/dri/renderD131" {
		t.Errorf("intel: %+v", intel)
	}
	if nv.Vendor != "nvidia" || nv.Model != "NVIDIA GeForce RTX 3090" || nv.Driver != "nvidia" {
		t.Errorf("nvidia: %+v", nv)
	}
	if rx570.Model != "AMD Radeon RX 570" || rx570.MemMB != 4096 || rx570.MemUsedMB != 940 || rx570.UtilPct != 17 ||
		rx570.TempC != 48 || rx570.PowerW != 35 || rx570.Target != "gfx803" || !rx570.KFD || rx570.RenderNode != "/dev/dri/renderD129" {
		t.Errorf("rx 570: %+v", rx570)
	}
	if navi.Model != "AMD Radeon RX 7900 XTX" || navi.Target != "gfx1100" || navi.MemMB != 24560 {
		t.Errorf("navi 31: %+v", navi)
	}
}

func TestGPUNameWithoutTheDatabase(t *testing.T) {
	h, _ := fakeFleet(t)
	h.pciIDs = nil
	pciNamesMu.Lock()
	clear(pciNames)
	pciNamesMu.Unlock()
	defer func() { pciNamesMu.Lock(); clear(pciNames); pciNamesMu.Unlock() }()
	for _, g := range h.detect() {
		if g.Vendor == "amd" && g.Slot == "0000:03:00.0" && g.Model != "AMD GPU 1002:67df" {
			t.Fatalf("fallback name %q", g.Model)
		}
	}
}

func TestGPUCapabilitiesPerCard(t *testing.T) {
	h, _ := fakeFleet(t)
	gpus := mergeNVIDIASMI(h.detect(), parseNVIDIASMI("00000000:01:00.0, NVIDIA GeForce RTX 3090, 24576, 2474, 2, 45, 108.3, 30\n"))
	caps := func(dockerNVIDIA bool) map[string][]string {
		h.assignCaps(gpus, dockerNVIDIA)
		out := map[string][]string{}
		for _, g := range gpus {
			out[g.Model] = g.Caps
		}
		return out
	}
	got := caps(false)
	// workstation today: the card is here, Docker can't pass it on.
	if c := got["NVIDIA GeForce RTX 3090"]; len(c) != 0 {
		t.Errorf("NVIDIA without Docker's runtime offered %v", c)
	}
	// gpubox's Polaris: VA-API, Vulkan and OpenGL through Mesa, but no ROCm.
	if c := got["AMD Radeon RX 570"]; !slices.Equal(c, []string{"vaapi", "vulkan", "opengl"}) {
		t.Errorf("RX 570: %v", c)
	}
	if c := got["AMD Radeon RX 7900 XTX"]; !slices.Equal(c, []string{"vaapi", "vulkan", "opengl", "rocm"}) {
		t.Errorf("RX 7900 XTX: %v", c)
	}
	if c := got["Intel Iris Xe Graphics"]; !slices.Equal(c, []string{"vaapi", "vulkan", "opengl"}) {
		t.Errorf("Iris Xe: %v", c)
	}
	got = caps(true)
	if c := got["NVIDIA GeForce RTX 3090"]; !slices.Equal(c, []string{"cuda", "nvenc", "vulkan", "opengl"}) {
		t.Errorf("NVIDIA with the runtime: %v", c)
	}
	// nvidia-smi's live figures landed on the sysfs card.
	for _, g := range gpus {
		if g.Vendor == "nvidia" && (g.MemMB != 24576 || g.PowerW != 108 || !g.SMI) {
			t.Errorf("merged: %+v", g)
		}
	}

	// vainfo, where installed, decides VA-API; without it and without a
	// VA-API driver on the host, it isn't offered.
	h.vainfo = func(string) (bool, bool) { return false, true }
	if c := caps(true)["AMD Radeon RX 570"]; slices.Contains(c, "vaapi") {
		t.Errorf("vainfo failed but vaapi offered: %v", c)
	}
	h.vainfo, h.vaDriver = nil, func(string) bool { return false }
	if c := caps(true)["Intel Iris Xe Graphics"]; slices.Contains(c, "vaapi") {
		t.Errorf("no VA-API driver but vaapi offered: %v", c)
	}

	// The machine advertises the union, in a fixed order, and no plain gpu.
	feats := gpuFeatures(publicGPUs(gpus))
	if !slices.Equal(feats, []string{"cuda", "nvenc", "vulkan", "opengl", "rocm"}) {
		t.Errorf("features %v", feats)
	}
}

func TestNVENCIsLeftOutOnCardsWithoutAnEncoder(t *testing.T) {
	h := gpuHost{}
	gpus := []hostGPU{{GPU: model.GPU{Vendor: "nvidia", Driver: "nvidia", Model: "NVIDIA A100-SXM4-80GB"}, SMI: true}}
	h.assignCaps(gpus, true)
	if slices.Contains(gpus[0].Caps, "nvenc") || !slices.Contains(gpus[0].Caps, "cuda") {
		t.Fatalf("A100: %v", gpus[0].Caps)
	}
}

func TestParseNVIDIASMIWithUnsupportedFields(t *testing.T) {
	g := parseNVIDIASMI("00000000:01:00.0, NVIDIA GeForce RTX 3090, 24576, 1200, [N/A], 52, [N/A], [N/A]\n")
	if len(g) != 1 || g[0].BusID != "00000000:01:00.0" || g[0].MemUsedMB != 1200 || g[0].TempC != 52 || g[0].UtilPct != 0 {
		t.Fatalf("%+v", g)
	}
	// Without sysfs (Windows) nvidia-smi's cards are kept as they are.
	if got := mergeNVIDIASMI(nil, g); len(got) != 1 || got[0].Driver != "nvidia" || !got[0].SMI {
		t.Fatalf("%+v", got)
	}
}

func TestGPURunArgsPerCapability(t *testing.T) {
	gids := func(paths ...string) []int {
		if slices.Contains(paths, "/dev/kfd") {
			return []int{983, 987}
		}
		return []int{987}
	}
	nv := hostGPU{GPU: model.GPU{Vendor: "nvidia", Driver: "nvidia", Caps: []string{"cuda", "nvenc", "vulkan", "opengl"}}}
	amd := hostGPU{GPU: model.GPU{Vendor: "amd", Driver: "amdgpu", Caps: []string{"vaapi", "vulkan", "opengl"}}}
	rocm := hostGPU{GPU: model.GPU{Vendor: "amd", Driver: "amdgpu", Caps: []string{"vaapi", "vulkan", "opengl", "rocm"}}}
	cases := []struct {
		name     string
		want     []string
		cudaSpec bool
		gpus     []hostGPU
		args     string
		env      string
	}{
		{"no GPU asked", []string{"linux"}, false, []hostGPU{nv, amd}, "", ""},
		{"cuda", []string{"cuda"}, false, []hostGPU{nv, amd}, "--gpus all", ""},
		{"gpu alias", []string{"gpu"}, false, []hostGPU{nv}, "--gpus all", ""},
		{"devcontainer gpu", nil, true, []hostGPU{nv}, "--gpus all", ""},
		{"nvenc", []string{"nvenc"}, false, []hostGPU{nv}, "--gpus all", "all"},
		{"vaapi on AMD", []string{"vaapi"}, false, []hostGPU{nv, amd}, "--device /dev/dri --group-add 987", ""},
		{"vulkan on AMD only", []string{"vulkan"}, false, []hostGPU{amd}, "--device /dev/dri --group-add 987", ""},
		{"vulkan on NVIDIA only", []string{"vulkan"}, false, []hostGPU{nv}, "--gpus all", "all"},
		{"rocm", []string{"rocm"}, false, []hostGPU{rocm}, "--device /dev/dri --device /dev/kfd --group-add 983 --group-add 987", ""},
		{"metal is the Mac's", []string{"metal"}, false, []hostGPU{amd}, "", ""},
	}
	for _, c := range cases {
		r := gpuRunFor(c.want, c.cudaSpec, c.gpus, gids)
		if got := strings.Join(r.Args, " "); got != c.args {
			t.Errorf("%s: args %q, want %q", c.name, got, c.args)
		}
		if r.Env["NVIDIA_DRIVER_CAPABILITIES"] != c.env {
			t.Errorf("%s: env %v", c.name, r.Env)
		}
	}
}
