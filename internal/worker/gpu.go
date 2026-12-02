package worker

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"takt.now/takt/internal/model"
)

// A machine offers a GPU by what jobs can do with it (cuda, nvenc, vaapi,
// vulkan, opengl, rocm, metal), never by vendor, and only what a job in a
// container there can really use: an NVIDIA card through Docker's NVIDIA
// runtime, an AMD or Intel one through its /dev/dri render node.

// gpuVendors are the PCI vendors whose cards Takt offers.
var gpuVendors = map[string]string{"10de": "nvidia", "1002": "amd", "8086": "intel"}

// rocmTargets are the shader ISAs current ROCm (6.4 and 7) supports on
// Linux. Polaris (gfx803) and Vega (gfx900, gfx906) were dropped: the
// runtime loads on them and fails on the first kernel.
var rocmTargets = map[string]bool{
	"gfx908": true, "gfx90a": true, "gfx942": true, "gfx950": true,
	"gfx1030": true, "gfx1100": true, "gfx1101": true, "gfx1102": true,
	"gfx1150": true, "gfx1151": true, "gfx1200": true, "gfx1201": true,
}

// hostGPU is a card as the worker sees it: what the dashboard shows, and
// the devices a container needs to use it.
type hostGPU struct {
	model.GPU
	Slot       string // PCI address, e.g. 0000:01:00.0
	RenderNode string // e.g. /dev/dri/renderD128; "" when the driver made none
	KFD        bool   // /dev/kfd is there: ROCm's compute interface
	SMI        bool   // nvidia-smi answered for it: the driver works
}

// gpuHost is where detection looks, so tests can point it at a fake tree.
type gpuHost struct {
	root string // prefix for /sys and /dev; "" on the real machine
	// vainfo runs vainfo on a render node: ran is false when it isn't installed.
	vainfo func(node string) (ok, ran bool)
	// vaDriver says whether the host has a VA-API driver (radeonsi, iHD, i965).
	vaDriver func(name string) bool
	pciIDs   []string // pci.ids databases to name cards from
}

func realGPUHost() gpuHost {
	return gpuHost{vainfo: cachedVAInfo, vaDriver: hostVADriver,
		pciIDs: []string{"/usr/share/hwdata/pci.ids", "/usr/share/misc/pci.ids", "/usr/share/pci.ids"}}
}

func (h gpuHost) path(p string) string { return filepath.Join(h.root, p) }

var cardName = regexp.MustCompile(`^card[0-9]+$`)

// detect lists the machine's NVIDIA, AMD and Intel cards from sysfs,
// skipping simple framebuffers, virtual cards and cards bound to vfio
// (passed to a VM).
func (h gpuHost) detect() []hostGPU {
	cards, _ := os.ReadDir(h.path("/sys/class/drm"))
	var gpus []hostGPU
	seen := map[string]bool{}
	for _, c := range cards {
		if !cardName.MatchString(c.Name()) {
			continue
		}
		dev := h.path("/sys/class/drm/" + c.Name() + "/device")
		ue := readUevent(filepath.Join(dev, "uevent"))
		id := strings.ToLower(ue["PCI_ID"])
		vendorID, deviceID, _ := strings.Cut(id, ":")
		vendor := gpuVendors[vendorID]
		driver := ue["DRIVER"]
		slot := ue["PCI_SLOT_NAME"]
		if vendor == "" || !strings.HasPrefix(ue["PCI_CLASS"], "3") || driver == "" || driver == "vfio-pci" || driver == "pci-stub" || seen[slot] {
			continue
		}
		seen[slot] = true
		g := hostGPU{Slot: slot}
		g.Vendor, g.Driver = vendor, driver
		g.Model = h.modelName(vendorID, deviceID, strings.ToLower(ue["PCI_SUBSYS_ID"]))
		if nodes, err := os.ReadDir(filepath.Join(dev, "drm")); err == nil {
			for _, n := range nodes {
				if strings.HasPrefix(n.Name(), "renderD") {
					if _, err := os.Stat(h.path("/dev/dri/" + n.Name())); err == nil {
						g.RenderNode = "/dev/dri/" + n.Name()
					}
				}
			}
		}
		switch vendor {
		case "amd":
			g.MemMB = int(readInt64(filepath.Join(dev, "mem_info_vram_total")) / (1 << 20))
			g.MemUsedMB = int(readInt64(filepath.Join(dev, "mem_info_vram_used")) / (1 << 20))
			if b, err := os.ReadFile(filepath.Join(dev, "gpu_busy_percent")); err == nil {
				if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
					g.UtilPct, g.UtilKnown = n, true
				}
			}
			if hw, _ := filepath.Glob(filepath.Join(dev, "hwmon", "hwmon*")); len(hw) > 0 {
				g.TempC = int(readInt64(filepath.Join(hw[0], "temp1_input")) / 1000)
				uw := readInt64(filepath.Join(hw[0], "power1_average"))
				if uw == 0 {
					uw = readInt64(filepath.Join(hw[0], "power1_input"))
				}
				g.PowerW = int((uw + 500000) / 1000000)
			}
			g.Target = h.amdTarget(g.RenderNode)
			_, err := os.Stat(h.path("/dev/kfd"))
			g.KFD = err == nil
		case "intel":
			// An integrated GPU sits on the root bus and uses system memory.
			g.Shared = strings.Contains(slot, ":00:")
		}
		gpus = append(gpus, g)
	}
	// Discrete cards first: the dashboard's GPU history follows the first card.
	sort.Slice(gpus, func(i, j int) bool {
		if gpus[i].Shared != gpus[j].Shared {
			return !gpus[i].Shared
		}
		return gpus[i].Slot < gpus[j].Slot
	})
	return gpus
}

// amdTarget reads the shader ISA ROCm's driver reports for the card with
// this render node: gfx_target_version 80003 is gfx803, 90010 is gfx90a.
func (h gpuHost) amdTarget(renderNode string) string {
	minor := strings.TrimPrefix(filepath.Base(renderNode), "renderD")
	if minor == "" || renderNode == "" {
		return ""
	}
	props, _ := filepath.Glob(h.path("/sys/class/kfd/kfd/topology/nodes/*/properties"))
	for _, p := range props {
		kv := readKV(p)
		if kv["drm_render_minor"] != minor {
			continue
		}
		v, err := strconv.Atoi(kv["gfx_target_version"])
		if err != nil || v == 0 {
			return ""
		}
		return "gfx" + strconv.Itoa(v/10000) + strconv.Itoa(v/100%100) + strconv.FormatInt(int64(v%100), 16)
	}
	return ""
}

// noNVENC are NVIDIA data-centre and entry cards without a video encoder.
var noNVENC = regexp.MustCompile(`(?i)\b(A100|A30|H100|H200|H800|B100|B200|GT 1030|MX\d{3})\b`)

// assignCaps fills in what jobs here can use each card for. dockerNVIDIA
// says Docker has the NVIDIA runtime; on a Linux machine CUDA reaches a
// container only through it.
func (h gpuHost) assignCaps(gpus []hostGPU, dockerNVIDIA bool) {
	for i := range gpus {
		g := &gpus[i]
		var caps []string
		switch g.Driver {
		case "nvidia":
			if dockerNVIDIA && g.SMI {
				caps = append(caps, "cuda")
				if !noNVENC.MatchString(g.Model) {
					caps = append(caps, "nvenc")
				}
				caps = append(caps, "vulkan", "opengl")
			}
		case "amdgpu", "i915", "xe":
			if g.RenderNode == "" {
				break
			}
			if h.hasVAAPI(*g) {
				caps = append(caps, "vaapi")
			}
			caps = append(caps, "vulkan", "opengl") // Mesa: RADV and radeonsi, ANV and iris
			if g.Driver == "amdgpu" && g.KFD && rocmTargets[g.Target] {
				caps = append(caps, "rocm")
			}
		}
		g.Caps = caps
	}
}

// hasVAAPI is conservative: vainfo opening the card where it's installed,
// else the Mesa or Intel VA-API driver for it on the host.
func (h gpuHost) hasVAAPI(g hostGPU) bool {
	if h.vainfo != nil {
		if ok, ran := h.vainfo(g.RenderNode); ran {
			return ok
		}
	}
	if h.vaDriver == nil {
		return false
	}
	if g.Driver == "amdgpu" {
		return h.vaDriver("radeonsi")
	}
	return h.vaDriver("iHD") || h.vaDriver("i965")
}

// gpuFeatures are the GPU capabilities a machine advertises: every card's.
func gpuFeatures(gpus []model.GPU) []string {
	var out []string
	for _, c := range model.GPUCapabilities {
		for _, g := range gpus {
			if g.HasAnyCap(c) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// probeHostGPUs finds this machine's cards with nvidia-smi's live figures
// for NVIDIA ones. Capabilities come later, once Docker's runtimes are known.
func probeHostGPUs() []hostGPU {
	switch runtime.GOOS {
	case "darwin":
		if chip := appleChip(); chip != "" {
			g := hostGPU{GPU: model.GPU{Vendor: "apple", Model: chip + " GPU", Shared: true}}
			if out, err := output("ioreg", ioregGPUArgs...); err == nil {
				if util, used, ok := parseIORegAccelerator(string(out)); ok {
					g.UtilPct, g.UtilKnown, g.MemUsedMB = util, true, used
				}
			}
			return []hostGPU{g}
		}
		return nil
	case "linux":
		return mergeNVIDIASMI(realGPUHost().detect(), nvidiaSMI())
	default:
		gpus := mergeNVIDIASMI(wmiGPUs(), nvidiaSMI()) // Windows: its own list, and nvidia-smi's
		windowsGPULive(gpus)
		return gpus
	}
}

func publicGPUs(h []hostGPU) []model.GPU {
	var out []model.GPU
	for _, g := range h {
		out = append(out, g.GPU)
	}
	return out
}

// smiGPU is one row of nvidia-smi.
type smiGPU struct {
	BusID string
	model.GPU
}

// mergeNVIDIASMI puts nvidia-smi's name, memory and live figures on the
// sysfs cards they belong to (by PCI address). Cards it lists that sysfs
// didn't (no /sys: Windows) are added as they are.
func mergeNVIDIASMI(gpus []hostGPU, smi []smiGPU) []hostGPU {
	used := make([]bool, len(smi))
	for i := range gpus {
		if gpus[i].Vendor != "nvidia" {
			continue
		}
		for k, s := range smi {
			if !used[k] && sameSlot(s.BusID, gpus[i].Slot) {
				used[k] = true
				drv := gpus[i].Driver
				gpus[i].GPU = s.GPU
				gpus[i].Driver = drv
				gpus[i].SMI = true
				break
			}
		}
	}
	for k, s := range smi {
		if !used[k] {
			g := hostGPU{GPU: s.GPU, Slot: s.BusID, SMI: true}
			g.Driver = "nvidia"
			gpus = append(gpus, g)
		}
	}
	return gpus
}

// sameSlot compares nvidia-smi's 00000000:01:00.0 with sysfs's 0000:01:00.0.
func sameSlot(a, b string) bool {
	tail := func(s string) string {
		s = strings.ToLower(s)
		if i := strings.Index(s, ":"); i >= 0 {
			return s[i+1:]
		}
		return s
	}
	return a != "" && b != "" && tail(a) == tail(b)
}

func nvidiaSMI() []smiGPU {
	if _, err := exec.LookPath("nvidia-smi"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=pci.bus_id,name,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw,fan.speed", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	return parseNVIDIASMI(string(out))
}

func parseNVIDIASMI(out string) []smiGPU {
	var gpus []smiGPU
	num := func(parts []string, i int) int {
		if i >= len(parts) {
			return 0
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(parts[i]), 64)
		if err != nil {
			return 0 // [N/A] or [Not Supported]
		}
		return int(f + 0.5)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 3 {
			continue
		}
		utilKnown := false
		if len(parts) > 4 {
			_, err := strconv.ParseFloat(strings.TrimSpace(parts[4]), 64)
			utilKnown = err == nil
		}
		gpus = append(gpus, smiGPU{BusID: strings.TrimSpace(parts[0]), GPU: model.GPU{
			UtilKnown: utilKnown,
			Vendor:    "nvidia",
			Model:     strings.TrimSpace(parts[1]),
			Driver:    "nvidia",
			MemMB:     num(parts, 2),
			MemUsedMB: num(parts, 3),
			UtilPct:   num(parts, 4),
			TempC:     num(parts, 5),
			PowerW:    num(parts, 6),
			FanPct:    num(parts, 7),
		}})
	}
	return gpus
}

var vendorShort = map[string]string{"10de": "NVIDIA", "1002": "AMD", "8086": "Intel"}

var (
	pciNamesMu sync.Mutex
	pciNames   = map[string]string{}
)

// modelName names a card from the pci.ids database: the marketing name in
// the device's brackets ("GA102 [GeForce RTX 3090]"), or the board's own
// name where that lists several ("Ellesmere [Radeon RX 470/480/570...]" on
// a Radeon RX 570 board). Without the database it is the vendor and ids.
func (h gpuHost) modelName(vendorID, deviceID, subsys string) string {
	key := vendorID + ":" + deviceID + ":" + subsys
	pciNamesMu.Lock()
	defer pciNamesMu.Unlock()
	if n, ok := pciNames[key]; ok {
		return n
	}
	short := vendorShort[vendorID]
	name := short + " GPU " + vendorID + ":" + deviceID
	for _, db := range h.pciIDs {
		dev, board, ok := lookupPCIIDs(db, vendorID, deviceID, strings.Replace(subsys, ":", " ", 1))
		if !ok {
			continue
		}
		n := dev
		if i, j := strings.Index(dev, "["), strings.LastIndex(dev, "]"); i >= 0 && j > i {
			n = dev[i+1 : j]
		}
		if board != "" && strings.Contains(n, "/") {
			n = board
		}
		if !strings.HasPrefix(strings.ToLower(n), strings.ToLower(short)) {
			n = short + " " + n
		}
		name = n
		break
	}
	pciNames[key] = name
	return name
}

// lookupPCIIDs finds a device's name, and its board's (subsys "1458 22f0"),
// in a pci.ids file.
func lookupPCIIDs(path, vendorID, deviceID, subsys string) (dev, board string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	inVendor, inDevice := false, false
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		switch {
		case line[0] != '\t':
			if inVendor {
				return dev, board, ok
			}
			inVendor = strings.HasPrefix(line, vendorID+"  ")
		case !inVendor:
		case strings.HasPrefix(line, "\t\t"):
			if inDevice && subsys != "" && strings.HasPrefix(line[2:], subsys+"  ") {
				board = strings.TrimSpace(line[2+len(subsys):])
			}
		default:
			if inDevice {
				return dev, board, ok
			}
			if strings.HasPrefix(line[1:], deviceID+"  ") {
				inDevice, ok = true, true
				dev = strings.TrimSpace(line[1+len(deviceID):])
			}
		}
	}
	return dev, board, ok
}

func readUevent(path string) map[string]string {
	kv := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return kv
	}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			kv[k] = strings.TrimSpace(v)
		}
	}
	return kv
}

// readKV reads "key value" lines, as KFD's topology properties are.
func readKV(path string) map[string]string {
	kv := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return kv
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			kv[f[0]] = f[1]
		}
	}
	return kv
}

func readInt64(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

// vaDriverDirs are where distributions put VA-API drivers.
var vaDriverDirs = []string{"/usr/lib/dri", "/usr/lib64/dri", "/usr/lib/x86_64-linux-gnu/dri", "/usr/lib/aarch64-linux-gnu/dri", "/usr/local/lib/dri"}

func hostVADriver(name string) bool {
	dirs := vaDriverDirs
	if p := os.Getenv("LIBVA_DRIVERS_PATH"); p != "" {
		dirs = append(filepath.SplitList(p), dirs...)
	}
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, name+"_drv_video.so")); err == nil {
			return true
		}
	}
	return false
}

// gpuRun is how a container gets the GPUs its job asked for.
type gpuRun struct {
	Args []string          // docker create options
	Env  map[string]string // set unless the job sets them itself
}

// gpuRunFor hands a job the cards for the GPU capabilities it asked for
// (want, its features) and nothing else: an NVIDIA card through Docker's
// NVIDIA runtime (--gpus all), an AMD or Intel one as its /dev/dri render
// nodes, plus /dev/kfd for rocm. cudaSpec is a devcontainer's
// hostRequirements.gpu, which means cuda. The job runs as a non-root user,
// so it joins the groups that own the device files (by number: the image
// has its own group names). devGIDs reports those groups.
func gpuRunFor(want []string, cudaSpec bool, gpus []hostGPU, devGIDs func(paths ...string) []int) gpuRun {
	var caps []string
	for _, f := range want {
		if c := model.GPUCapability(f); model.IsGPUCapability(c) && c != "metal" {
			caps = append(caps, c)
		}
	}
	if cudaSpec {
		caps = append(caps, "cuda")
	}
	var nvidia, dri, kfd, graphics bool
	for _, c := range caps {
		found := false
		for _, g := range gpus {
			if !g.HasAnyCap(c) {
				continue
			}
			found = true
			if g.Driver == "nvidia" {
				nvidia = true
				graphics = graphics || c != "cuda"
			} else {
				dri = true
				kfd = kfd || c == "rocm"
			}
		}
		// Placed here without the capability (a probe from before it
		// changed): ask Docker for the card anyway, so the job fails saying
		// why rather than running without it.
		if !found {
			switch c {
			case "cuda", "nvenc":
				nvidia = true
				graphics = graphics || c != "cuda"
			default:
				dri = true
				kfd = kfd || c == "rocm"
			}
		}
	}
	var r gpuRun
	if nvidia {
		r.Args = append(r.Args, "--gpus", "all")
		if graphics {
			// The runtime mounts only compute libraries by default: NVENC
			// needs video, Vulkan and OpenGL need graphics.
			r.Env = map[string]string{"NVIDIA_DRIVER_CAPABILITIES": "all"}
		}
	}
	if dri {
		paths := []string{"/dev/dri"}
		r.Args = append(r.Args, "--device", "/dev/dri")
		if kfd {
			paths = append(paths, "/dev/kfd")
			r.Args = append(r.Args, "--device", "/dev/kfd")
		}
		for _, gid := range devGIDs(paths...) {
			r.Args = append(r.Args, "--group-add", strconv.Itoa(gid))
		}
	}
	return r
}

// kvmDevice is the KVM device a job that asks for kvm gets; tests point
// it elsewhere.
var kvmDevice = "/dev/kvm"

// kvmRunArgs are the docker create options that hand a job asking for kvm
// (want, its features) the device and the group that owns it, where the
// device is there; nothing for a job that didn't ask.
func kvmRunArgs(want []string, device string, devGIDs func(paths ...string) []int) []string {
	if !slices.Contains(want, "kvm") {
		return nil
	}
	if _, err := os.Stat(device); err != nil {
		return nil // placed here without KVM after all: its VM says why
	}
	args := []string{"--device", device}
	for _, gid := range devGIDs(device) {
		args = append(args, "--group-add", strconv.Itoa(gid))
	}
	return args
}

// asksGPU says whether features name a GPU capability a container can use.
func asksGPU(features []string) bool {
	for _, f := range features {
		if c := model.GPUCapability(f); model.IsGPUCapability(c) && c != "metal" {
			return true
		}
	}
	return false
}

// localGPUs is this machine's cards with what jobs can use them for now.
func localGPUs() []hostGPU {
	gpus := probeHostGPUs()
	if len(gpus) > 0 && runtime.GOOS == "linux" {
		sp := loadStaticProbe()
		realGPUHost().assignCaps(gpus, sp.Docker != nil && sp.Docker.GPU)
	}
	return gpus
}

var (
	vainfoMu    sync.Mutex
	vainfoCache = map[string]vainfoResult{}
)

type vainfoResult struct {
	ok, ran bool
	at      time.Time
}

// cachedVAInfo runs vainfo on a render node at most every ten minutes: it
// loads the whole driver, too slow for every heartbeat.
func cachedVAInfo(node string) (ok, ran bool) {
	vainfoMu.Lock()
	defer vainfoMu.Unlock()
	if r, hit := vainfoCache[node]; hit && time.Since(r.at) < 10*time.Minute {
		return r.ok, r.ran
	}
	r := vainfoResult{at: time.Now()}
	if _, err := exec.LookPath("vainfo"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		r.ran = true
		r.ok = exec.CommandContext(ctx, "vainfo", "--display", "drm", "--device", node).Run() == nil
		cancel()
	}
	vainfoCache[node] = r
	return r.ok, r.ran
}
