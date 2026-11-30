//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

// Windows-native jobs run like GitHub's hosted Windows runners: each in a
// fresh Windows 11 VM on a Linux KVM host, thrown away afterwards. The
// worker builds a base image itself (winimage.go), and each job boots a
// qcow2 overlay on it as a transient libvirt domain in the user's session
// (qemu:///session: no root daemon, no libvirt group), with user-mode
// networking that forwards a localhost port to the guest's OpenSSH. The job
// gets its checkout over that SSH connection, runs, streams its output and
// sends back its artifacts; then the domain is destroyed and the overlay
// deleted.

const (
	// MaxWindowsVMs is how many Windows VMs one host runs at a time.
	MaxWindowsVMs = 2

	winJobPrefix   = "takt-win-"      // job VMs: takt-win-<job>-r<attempt>
	winBuildPrefix = "takt-winbuild-" // the image build's VM
	winCheckPrefix = "takt-wincheck-" // the build's test boot

	// winImageFormat changes when an image built by an older Takt can't
	// serve jobs any more; such an image is rebuilt.
	winImageFormat = 1

	// The evaluation image runs 90 days from its install. Takt builds a new
	// one from 85 days, keeps the old one until it is ready, and stops
	// offering Windows at 90.
	winRebuildAge = 85 * 24 * time.Hour
	winExpireAge  = 90 * 24 * time.Hour
	winRetryAfter = time.Hour

	// winMinFreeGB is what a build needs: the ISO (8 GB), the drivers, and
	// the installed image (about 25 GB) with room to spare.
	winMinFreeGB = 60
)

var libvirtURI = "qemu:///session"

// windowsVMsWanted says whether this machine is one that runs Windows VMs:
// Linux on x86_64 with KVM. TAKT_WINDOWS_VMS=off opts a machine out.
func windowsVMsWanted() bool {
	if os.Getenv("TAKT_WINDOWS_VMS") == "off" || runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return false
	}
	_, err := os.Stat("/dev/kvm")
	return err == nil
}

// windowsImageDir is where the image lives: on the scratch disk when the
// machine has one (never the root disk on chalk and flow), else in the
// worker's cache, which onRootDisk says.
func windowsImageDir() (dir string, onRootDisk bool) {
	if d := os.Getenv("TAKT_WINDOWS_IMAGE_DIR"); d != "" {
		return d, false
	}
	if isMountPoint("/mnt/scratch-disk") {
		return "/mnt/scratch-disk/takt/images/windows", false
	}
	return filepath.Join(gitship.WorkerCacheDir(), "images", "windows"), true
}

func isMountPoint(dir string) bool {
	var a, b syscall.Stat_t
	if syscall.Stat(dir, &a) != nil || syscall.Stat(filepath.Dir(dir), &b) != nil {
		return false
	}
	return a.Dev != b.Dev
}

// winImage is a built image: its directory holds disk.qcow2, vars.fd (the
// firmware's variables, with Windows' boot entry), the SSH key jobs log in
// with, and image.json.
type winImage struct {
	Format  int       `json:"format"`
	BuiltAt time.Time `json:"built_at"`
	Windows string    `json:"windows,omitempty"`  // what `ver` says
	ISO     string    `json:"iso,omitempty"`      // the ISO it was installed from
	Code    string    `json:"code"`               // the OVMF firmware it boots with
	HostKey string    `json:"host_key,omitempty"` // the guest's sshd key, which every clone shares
	BootSec float64   `json:"boot_sec,omitempty"` // a clone's boot until SSH answers

	Dir string `json:"-"`
}

func (w winImage) disk() string { return filepath.Join(w.Dir, "disk.qcow2") }
func (w winImage) vars() string { return filepath.Join(w.Dir, "vars.fd") }
func (w winImage) key() string  { return filepath.Join(w.Dir, "id_ed25519") }

// usable says whether jobs can run in w at now: built by this Takt's
// format and within its evaluation.
func (w *winImage) usable(now time.Time) bool {
	return w != nil && w.Format == winImageFormat && now.Sub(w.BuiltAt) < winExpireAge
}

// currentWindowsImage reads the image dir/current points at, or nil.
func currentWindowsImage(dir string) *winImage {
	real, err := filepath.EvalSymlinks(filepath.Join(dir, "current"))
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(real, "image.json"))
	if err != nil {
		return nil
	}
	var w winImage
	if json.Unmarshal(raw, &w) != nil || w.BuiltAt.IsZero() {
		return nil
	}
	w.Dir = real
	if _, err := os.Stat(w.disk()); err != nil {
		return nil
	}
	return &w
}

// winBuildState is how far an image build got, in dir/build.json; the
// build is running while it holds dir/build.lock.
type winBuildState struct {
	Phase    string    `json:"phase,omitempty"` // downloading, installing, setting up, checking
	What     string    `json:"what,omitempty"`  // what it downloads: "Windows", "virtio drivers"
	Done     int64     `json:"done,omitempty"`  // bytes downloaded, or written to the disk while installing
	Total    int64     `json:"total,omitempty"`
	Error    string    `json:"error,omitempty"`
	FailedAt time.Time `json:"failed_at,omitempty"`
	Updated  time.Time `json:"updated"`
}

func (s winBuildState) progress() (string, int) {
	switch s.Phase {
	case "downloading":
		what := strings.TrimSpace("downloading " + s.What)
		if s.Total > 0 {
			pct := int(s.Done * 100 / s.Total)
			return fmt.Sprintf("%s %d%% of %s", what, pct, humanBytes(s.Total)), pct
		}
		return what, 0
	case "installing":
		if s.Done > 0 {
			return fmt.Sprintf("installing Windows, %s written", humanBytes(s.Done)), 0
		}
		return "installing Windows", 0
	case "setting up":
		return "setting up Windows: Git, no sleep or updates", 0
	case "checking":
		return "starting a test VM from the new image", 0
	}
	return "starting", 0
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", n/1024)
}

func readWinBuildState(dir string) winBuildState {
	var s winBuildState
	if raw, err := os.ReadFile(filepath.Join(dir, "build.json")); err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func writeWinBuildState(dir string, s winBuildState) {
	s.Updated = time.Now()
	raw, _ := json.Marshal(s)
	tmp := filepath.Join(dir, fmt.Sprintf("build.json.%d.tmp", os.Getpid()))
	if os.WriteFile(tmp, raw, 0o644) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, "build.json"))
	}
}

// winBuildRunning says whether a build holds dir/build.lock.
func winBuildRunning(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "build.lock"), os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// winImagePlan is what the worker does about its Windows image now.
type winImagePlan struct {
	Ready bool             // jobs can run here
	Build bool             // start a build now
	Note  *model.ReadyItem // what the dashboard says, if anything
}

// planWindowsImage is the image's state machine. No image: build one
// (downloading, installing, setting up, checking), then ready. From 85 days
// a new one is built beside it, and it stays ready until the new one
// replaces it or it reaches 90 days. A failed build is tried again after an
// hour. The note is never blocking: only Windows jobs wait for the image.
func planWindowsImage(now time.Time, cur *winImage, st winBuildState, building bool) winImagePlan {
	p := winImagePlan{Ready: cur.usable(now)}
	due := !p.Ready || now.Sub(cur.BuiltAt) >= winRebuildAge
	prefix := ""
	if p.Ready && due {
		prefix = "renewing (the evaluation ends " + cur.BuiltAt.Add(winExpireAge).Local().Format("2 Jan") + "): "
	}
	note := func(detail string, pct int) {
		p.Note = &model.ReadyItem{What: "Windows image", Detail: prefix + detail, Percent: pct}
	}
	switch {
	case building:
		note(st.progress())
	case !due:
	case st.Error != "" && now.Sub(st.FailedAt) < winRetryAfter:
		note("the build failed: "+st.Error+"; Takt tries again at "+st.FailedAt.Add(winRetryAfter).Local().Format("15:04"), 0)
	default:
		p.Build = true
		note("waiting to build", 0)
	}
	return p
}

// winHostCheck is what a KVM host has of what Windows VMs need.
type winHostCheck struct {
	KVMWritable bool
	Missing     []string // of virsh, virtqemud, qemu-system-x86_64, qemu-img, OVMF
	Distro      string   // os-release ID and ID_LIKE
	User        string
}

// winHostItem says what a KVM host still needs for Windows VMs, with the
// command that installs it. Only Windows jobs wait for it.
func winHostItem(c winHostCheck) (model.ReadyItem, bool) {
	if len(c.Missing) > 0 {
		pkgs, fix := winPackages(c.Distro, c.Missing)
		item := model.ReadyItem{What: "Windows VMs", Detail: "need " + strings.Join(c.Missing, ", ") + " (" + strings.Join(pkgs, " ") + ")"}
		item.Fix = fix
		return item, true
	}
	if !c.KVMWritable {
		user := c.User
		if user == "" {
			user = "$USER"
		}
		return model.ReadyItem{What: "Windows VMs", Detail: user + " can't use /dev/kvm",
			Fix: "sudo usermod -aG kvm " + user + ", then " + restartUserServices}, true
	}
	return model.ReadyItem{}, false
}

// winPackages names the packages that bring the missing tools on distro,
// and the command that installs them.
func winPackages(distro string, missing []string) ([]string, string) {
	family := "arch"
	switch {
	case strings.Contains(distro, "arch"):
	case strings.Contains(distro, "debian") || strings.Contains(distro, "ubuntu"):
		family = "debian"
	case strings.Contains(distro, "fedora") || strings.Contains(distro, "rhel"):
		family = "fedora"
	default:
		family = ""
	}
	byTool := map[string]map[string][]string{
		"arch":   {"virsh": {"libvirt"}, "virtqemud": {"libvirt"}, "qemu-system-x86_64": {"qemu-system-x86"}, "qemu-img": {"qemu-img"}, "OVMF": {"edk2-ovmf"}},
		"debian": {"virsh": {"libvirt-clients"}, "virtqemud": {"libvirt-daemon", "libvirt-daemon-driver-qemu"}, "qemu-system-x86_64": {"qemu-system-x86"}, "qemu-img": {"qemu-utils"}, "OVMF": {"ovmf"}},
		"fedora": {"virsh": {"libvirt-client"}, "virtqemud": {"libvirt-daemon-driver-qemu"}, "qemu-system-x86_64": {"qemu-kvm"}, "qemu-img": {"qemu-img"}, "OVMF": {"edk2-ovmf"}},
	}
	if family == "" {
		return []string{"libvirt", "QEMU", "OVMF"}, "install libvirt (virsh and virtqemud), QEMU's x86_64 system emulator with qemu-img, and OVMF (UEFI firmware)"
	}
	var pkgs []string
	seen := map[string]bool{}
	for _, t := range missing {
		for _, p := range byTool[family][t] {
			if !seen[p] {
				seen[p] = true
				pkgs = append(pkgs, p)
			}
		}
	}
	switch family {
	case "debian":
		return pkgs, "sudo apt install " + strings.Join(pkgs, " ")
	case "fedora":
		return pkgs, "sudo dnf install " + strings.Join(pkgs, " ")
	}
	return pkgs, "sudo pacman -S --needed " + strings.Join(pkgs, " ")
}

// ovmfPairs are UEFI firmware images and their variable templates, as the
// distros ship them. Windows 11 needs UEFI; Secure Boot and the TPM are
// skipped through the answer file's LabConfig, so the plain build will do.
var ovmfPairs = [][2]string{
	{"/usr/share/edk2/x64/OVMF_CODE.4m.fd", "/usr/share/edk2/x64/OVMF_VARS.4m.fd"},           // Arch
	{"/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"},                   // Debian, Ubuntu
	{"/usr/share/edk2/ovmf/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_VARS.fd"},               // Fedora
	{"/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/OVMF/OVMF_VARS.fd"},                         // older Debian
	{"/usr/share/edk2-ovmf/x64/OVMF_CODE.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.fd"},       // older Arch
	{"/usr/share/qemu/edk2-x86_64-code.fd", "/usr/share/qemu/edk2-i386-vars.fd"},             // QEMU's own
	{"/usr/share/edk2/x64/OVMF_CODE.fd", "/usr/share/edk2/x64/OVMF_VARS.fd"},                 // Arch, 2 MB
	{"/usr/local/share/qemu/edk2-x86_64-code.fd", "/usr/local/share/qemu/edk2-i386-vars.fd"}, // built from source
}

func findOVMF() (code, vars string, ok bool) {
	for _, p := range ovmfPairs {
		if fileExists(p[0]) && fileExists(p[1]) {
			return p[0], p[1], true
		}
	}
	return "", "", false
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func lookTool(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for _, d := range []string{"/usr/sbin", "/usr/libexec", "/usr/lib/qemu"} {
		if fileExists(filepath.Join(d, name)) {
			return true
		}
	}
	return false
}

func checkWindowsHost() winHostCheck {
	c := winHostCheck{User: os.Getenv("USER")}
	c.KVMWritable = syscall.Access("/dev/kvm", 2) == nil // W_OK
	for _, t := range []string{"virsh", "virtqemud", "qemu-system-x86_64", "qemu-img"} {
		if !lookTool(t) && !(t == "virtqemud" && lookTool("libvirtd")) {
			c.Missing = append(c.Missing, t)
		}
	}
	if _, _, ok := findOVMF(); !ok {
		c.Missing = append(c.Missing, "OVMF")
	}
	if raw, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if k, v, ok := strings.Cut(l, "="); ok && (k == "ID" || k == "ID_LIKE") {
				c.Distro += " " + strings.Trim(v, `"`)
			}
		}
	}
	return c
}

var (
	winHostMu   sync.Mutex
	winHostAt   time.Time
	winHostItm  model.ReadyItem
	winHostBad  bool
	winHostDone bool
)

// windowsHostProblem is winHostItem for this machine, checked at most every
// half minute.
func windowsHostProblem() (model.ReadyItem, bool) {
	winHostMu.Lock()
	defer winHostMu.Unlock()
	if winHostDone && time.Since(winHostAt) < 30*time.Second {
		return winHostItm, winHostBad
	}
	winHostItm, winHostBad = winHostItem(checkWindowsHost())
	winHostAt, winHostDone = time.Now(), true
	return winHostItm, winHostBad
}

// windowsReadiness is this machine's note about Windows VMs: what it needs
// installed, or how far its image is.
func windowsReadiness() []model.ReadyItem {
	if !windowsVMsWanted() {
		return nil
	}
	if item, bad := windowsHostProblem(); bad {
		return []model.ReadyItem{item}
	}
	dir, onRoot := windowsImageDir()
	plan := planWindowsImage(time.Now(), currentWindowsImage(dir), readWinBuildState(dir), winBuildRunning(dir))
	if plan.Note == nil {
		return nil
	}
	if plan.Build {
		if free := freeGB(dir); free >= 0 && free < winMinFreeGB {
			plan.Note.Detail = fmt.Sprintf("needs %d GB free in %s to build, has %d GB", winMinFreeGB, dir, free)
		}
	}
	if onRoot {
		plan.Note.Detail += "; it is on the root disk (/mnt/scratch-disk isn't mounted)"
	}
	return []model.ReadyItem{*plan.Note}
}

// freeGB is the free space of the disk dir is on (or will be), or -1.
func freeGB(dir string) int {
	for d := dir; ; d = filepath.Dir(d) {
		var st syscall.Statfs_t
		if syscall.Statfs(d, &st) == nil {
			return int(uint64(st.Bavail) * uint64(st.Bsize) >> 30)
		}
		if d == filepath.Dir(d) {
			return -1
		}
	}
}

// windowsVMReady says whether this machine runs Windows jobs now: its
// tools are in and its image is built and within its evaluation.
func windowsVMReady() bool {
	if !windowsVMsWanted() {
		return false
	}
	if _, bad := windowsHostProblem(); bad {
		return false
	}
	dir, _ := windowsImageDir()
	return currentWindowsImage(dir).usable(time.Now())
}

// asksForWindows says whether a job's needs send it to a Windows VM.
func asksForWindows(features []string) bool {
	for _, f := range features {
		if f == "windows" || f == "windows-vm" {
			return true
		}
	}
	return false
}

// virsh runs virsh against the user's libvirt session; tests replace it.
var virsh = func(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "virsh", append([]string{"-c", libvirtURI}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("virsh %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(lastLines(string(out), 3)))
	}
	return string(out), nil
}

// ensureLibvirtSession starts the user's libvirt daemon as a unit of its
// own in takt-jobs.slice when none runs. Left to virsh, the daemon would
// start inside the job that first asked, and the job's end would take it
// down with every VM it runs.
var ensureLibvirtSession = func() {
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	for _, sock := range []string{"virtqemud-sock", "libvirt-sock"} {
		if c, err := net.DialTimeout("unix", filepath.Join(rt, "libvirt", sock), time.Second); err == nil {
			c.Close()
			return
		}
	}
	daemon := ""
	for _, name := range []string{"virtqemud", "libvirtd"} {
		if p, err := exec.LookPath(name); err == nil {
			daemon = p
			break
		}
		for _, d := range []string{"/usr/sbin", "/usr/bin"} {
			if fileExists(filepath.Join(d, name)) {
				daemon = filepath.Join(d, name)
				break
			}
		}
		if daemon != "" {
			break
		}
	}
	if daemon == "" {
		return
	}
	if hasSystemdUser() {
		_ = exec.Command("systemd-run", "--user", "--quiet", "--collect", "--unit=takt-libvirt",
			"--slice=takt-jobs.slice", "--description=libvirt for Takt's Windows VMs", "--", daemon).Run()
	} else {
		cmd := exec.Command(daemon)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if cmd.Start() == nil {
			_ = cmd.Process.Release()
		}
	}
	for i := 0; i < 20; i++ {
		for _, sock := range []string{"virtqemud-sock", "libvirt-sock"} {
			if c, err := net.DialTimeout("unix", filepath.Join(rt, "libvirt", sock), time.Second); err == nil {
				c.Close()
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// winDomain is a Windows VM as libvirt runs it.
type winDomain struct {
	Name      string
	Cores     int
	MemMB     int
	Disk      string
	DiskCache string // "unsafe" for a job's throwaway overlay
	Code      string // OVMF firmware
	Vars      string // this VM's copy of the firmware's variables
	CDROMs    []string
	SSHPort   int // the guest's port 22 on 127.0.0.1
}

// XML is the domain's libvirt definition: q35 with UEFI, Hyper-V
// enlightenments (Windows runs much faster with them), a virtio disk, the
// install discs on SATA, and user-mode networking with the SSH port
// forwarded to localhost only. The clock is UTC, as is Windows' time zone
// in the image (the answer file sets it). The NIC is an e1000e, which Windows drives
// without extra drivers: jobs only need outbound traffic, through QEMU.
// It sits in slot 0x10 of the root bus: left to QEMU it took slot 1,
// which libvirt gives the VGA card.
func (d winDomain) XML() string {
	esc := xmlEscape
	var b strings.Builder
	fmt.Fprintf(&b, `<domain type='kvm' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>
  <name>%s</name>
  <memory unit='MiB'>%d</memory>
  <vcpu>%d</vcpu>
  <os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <loader readonly='yes' type='pflash'>%s</loader>
    <nvram>%s</nvram>
  </os>
  <features>
    <acpi/>
    <apic/>
    <hyperv mode='custom'>
      <relaxed state='on'/>
      <vapic state='on'/>
      <spinlocks state='on' retries='8191'/>
      <vpindex state='on'/>
      <synic state='on'/>
      <stimer state='on'/>
      <reset state='on'/>
      <frequencies state='on'/>
    </hyperv>
    <vmport state='off'/>
  </features>
  <cpu mode='host-passthrough' check='none' migratable='off'>
    <topology sockets='1' dies='1' cores='%d' threads='1'/>
  </cpu>
  <clock offset='utc'>
    <timer name='rtc' tickpolicy='catchup'/>
    <timer name='pit' tickpolicy='delay'/>
    <timer name='hpet' present='no'/>
    <timer name='hypervclock' present='yes'/>
  </clock>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>destroy</on_crash>
  <pm>
    <suspend-to-mem enabled='no'/>
    <suspend-to-disk enabled='no'/>
  </pm>
  <devices>
`, esc(d.Name), d.MemMB, d.Cores, esc(d.Code), esc(d.Vars), d.Cores)
	cache := d.DiskCache
	if cache == "" {
		cache = "writeback"
	}
	diskBoot := 1
	if len(d.CDROMs) > 0 {
		diskBoot = 2 // the install disc boots first; once Windows is on the disk, the disc's prompt times out to it
	}
	fmt.Fprintf(&b, `    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2' cache='%s' discard='unmap'/>
      <source file='%s'/>
      <target dev='vda' bus='virtio'/>
      <boot order='%d'/>
    </disk>
`, cache, esc(d.Disk), diskBoot)
	for i, iso := range d.CDROMs {
		boot := ""
		if i == 0 {
			boot = "\n      <boot order='1'/>"
		}
		fmt.Fprintf(&b, `    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='%s'/>
      <target dev='sd%c' bus='sata'/>
      <readonly/>%s
    </disk>
`, esc(iso), 'a'+i, boot)
	}
	fmt.Fprintf(&b, `    <graphics type='vnc' autoport='yes' listen='127.0.0.1'/>
    <video>
      <model type='vga'/>
    </video>
    <memballoon model='none'/>
  </devices>
  <qemu:commandline>
    <qemu:arg value='-netdev'/>
    <qemu:arg value='user,id=taktnet,hostfwd=tcp:127.0.0.1:%d-:22'/>
    <qemu:arg value='-device'/>
    <qemu:arg value='e1000e,netdev=taktnet,bus=pcie.0,addr=0x10'/>
  </qemu:commandline>
</domain>
`, d.SSHPort)
	return b.String()
}

// overlayArgs are qemu-img's arguments for a job's disk: a qcow2 overlay
// that reads from the image and keeps the job's writes, deleted after it.
func overlayArgs(base, overlay string) []string {
	return []string{"create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", base, overlay}
}

// winJobDomain names a job's VM; the reaper reads the job back from it.
func winJobDomain(jobID string, attempt int) string {
	return fmt.Sprintf("%s%s-r%d", winJobPrefix, sanitizeUnit(jobID), attempt)
}

// winJobOfDomain is the job a VM name belongs to, or "".
func winJobOfDomain(name string) string {
	rest, ok := strings.CutPrefix(name, winJobPrefix)
	if !ok {
		return ""
	}
	i := strings.LastIndex(rest, "-r")
	if i <= 0 {
		return ""
	}
	return rest[:i]
}

// freeLocalPort picks a free TCP port on 127.0.0.1 for a VM's SSH.
func freeLocalPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// winVM is a running Windows VM of Takt's.
type winVM struct {
	name string
	dir  string
	port int
}

// startWinVM boots a fresh VM from img: an overlay and a firmware variables
// copy in dir, a transient domain named name. stop destroys it and deletes
// dir. desktop gives the VM the lowest CPU and IO weights (Desktop mode).
func startWinVM(ctx context.Context, img winImage, name, dir string, cores, memMB int, desktop bool) (*winVM, error) {
	ensureLibvirtSession()
	_, _ = virsh(context.Background(), "destroy", name) // left by an earlier try
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	vm := &winVM{name: name, dir: dir}
	overlay := filepath.Join(dir, "disk.qcow2")
	if out, err := exec.CommandContext(ctx, "qemu-img", overlayArgs(img.disk(), overlay)...).CombinedOutput(); err != nil {
		vm.stop()
		return nil, fmt.Errorf("qemu-img: %v: %s", err, strings.TrimSpace(string(out)))
	}
	vars := filepath.Join(dir, "vars.fd")
	if err := copyVMFile(img.vars(), vars); err != nil {
		vm.stop()
		return nil, err
	}
	var lastErr error
	for try := 0; try < 3; try++ { // a port another process took between picking and binding
		port, err := freeLocalPort()
		if err != nil {
			vm.stop()
			return nil, err
		}
		d := winDomain{Name: name, Cores: cores, MemMB: memMB, Disk: overlay, DiskCache: "unsafe", Code: img.Code, Vars: vars, SSHPort: port}
		xmlPath := filepath.Join(dir, "domain.xml")
		if err := os.WriteFile(xmlPath, []byte(d.XML()), 0o600); err != nil {
			vm.stop()
			return nil, err
		}
		if _, lastErr = virsh(ctx, "create", xmlPath); lastErr == nil {
			vm.port = port
			if err := adoptVMScope(name, memMB, desktop); err != nil {
				fmt.Fprintf(os.Stderr, "takt: %s stays in libvirt's cgroup: %v\n", name, err)
			}
			return vm, nil
		}
	}
	vm.stop()
	return nil, lastErr
}

func (vm *winVM) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, _ = virsh(ctx, "destroy", vm.name)
	_ = os.RemoveAll(vm.dir)
}

func copyVMFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// runWindowsJob checks the snapshot out and runs the job in a fresh
// Windows VM.
func runWindowsJob(ctx context.Context, req ExecRequest, out io.Writer) ExecResult {
	if !windowsVMsWanted() {
		return ExecResult{ExitCode: 1, InfraError: "Windows VMs run only on Linux x86_64 machines with KVM"}
	}
	dir, _ := windowsImageDir()
	img := currentWindowsImage(dir)
	if !img.usable(time.Now()) {
		return ExecResult{ExitCode: 1, InfraError: "this machine's Windows image isn't ready"}
	}
	checkout, _, err := gitship.WorkerClone("", req.RepoID, req.RemoteGitURL, req.SnapshotRef, req.JobID)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "git checkout: " + err.Error()}
	}
	if err := gitship.SetBase("", req.RepoID, req.RemoteGitURL, req.BaseRef, req.BaseBranch, checkout); err != nil {
		fmt.Fprintf(out, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
	}
	return runInWindowsVM(ctx, *img, filepath.Join(dir, "jobs"), req, checkout, out)
}

// runInWindowsVM runs req in a fresh VM from img, with checkout as its
// work tree, and copies the artifacts it declared back into checkout.
func runInWindowsVM(ctx context.Context, img winImage, jobsDir string, req ExecRequest, checkout string, out io.Writer) ExecResult {
	start := time.Now()
	cores, mem := req.Cores, req.MemMB
	if cores < 2 {
		cores = 2
	}
	if mem < 4096 {
		mem = 4096 // Windows 11 needs 4 GB
	}
	name := winJobDomain(req.JobID, req.Attempt)
	fmt.Fprintf(out, "takt: starting a Windows VM (%d cores, %s) from the image built %s\n", cores, formatMemCap(mem), img.BuiltAt.Local().Format("2 Jan"))
	prepareJobSlices(req.Desktop)
	vm, err := startWinVM(ctx, img, name, filepath.Join(jobsDir, name), cores, mem, req.Desktop)
	if err != nil {
		return ExecResult{ExitCode: 1, InfraError: "Windows VM: " + err.Error()}
	}
	defer vm.stop()
	cl, err := waitWinSSH(ctx, vm.port, img.key(), img.HostKey, 5*time.Minute, nil)
	if err != nil {
		if ctx.Err() != nil {
			return ExecResult{ExitCode: 124, InfraError: "timeout"}
		}
		return ExecResult{ExitCode: 1, InfraError: "Windows VM didn't answer over SSH within 5 minutes: " + err.Error()}
	}
	defer cl.Close()
	fmt.Fprintf(out, "takt: Windows is up after %.0fs; copying the checkout in\n", time.Since(start).Seconds())

	// The job runs where it was submitted from, within the repository.
	sub := ""
	if s := filepath.ToSlash(filepath.Clean(req.WorkSubdir)); req.WorkSubdir != "" && s != "." && !filepath.IsAbs(s) && s != ".." && !strings.HasPrefix(s, "../") {
		sub = s
	}
	script := winJobScript(req.Env, sub, req.PrepareCmd, winCommandLine(req.Command))
	if err := shipToWindows(ctx, cl, checkout, req.BaseBranch, script); err != nil {
		if ctx.Err() != nil {
			return ExecResult{ExitCode: 124, InfraError: "timeout"}
		}
		return ExecResult{ExitCode: 1, InfraError: "copy the checkout into the Windows VM: " + err.Error()}
	}
	prepSec := time.Since(start).Seconds()
	fmt.Fprintf(out, "takt: running in a Windows VM (%d cores, %s)\n", cores, formatMemCap(mem))

	runStart := time.Now()
	code, err := winRun(ctx, cl, `powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File C:\takt\job.ps1`, nil, out)
	res := ExecResult{ExitCode: code, PrepareSec: prepSec, RunSec: time.Since(runStart).Seconds()}
	if ctx.Err() == context.DeadlineExceeded {
		return ExecResult{ExitCode: 124, InfraError: "timeout", PrepareSec: prepSec}
	}
	if err != nil {
		res.ExitCode = 1
		res.InfraError = "Windows VM: " + err.Error()
		return res
	}
	if len(req.Artifacts) > 0 {
		if n, err := fetchWindowsArtifacts(ctx, cl, req.Artifacts, checkout); err != nil {
			fmt.Fprintf(out, "takt: couldn't copy the artifacts out of the Windows VM: %v\n", err)
		} else if n > 0 {
			fmt.Fprintf(out, "takt: copied %d artifact(s) out of the Windows VM\n", n)
		}
	}
	return res
}

// ReapWindowsVMs destroys the Windows VMs of jobs reapable accepts (ones the
// coordinator no longer runs) and deletes their overlays, including those a
// worker restart or a host reboot left behind. Tests set it to nil.
var ReapWindowsVMs = func(reapable func(job string) bool) {
	if !windowsVMsWanted() || !lookTool("virsh") {
		return
	}
	dir, _ := windowsImageDir()
	reapWindowsVMs(reapable, filepath.Join(dir, "jobs"))
}

func reapWindowsVMs(reapable func(job string) bool, jobsDir string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var reaped []string
	running := map[string]bool{}
	if out, err := virsh(ctx, "list", "--name"); err == nil {
		for _, name := range strings.Fields(out) {
			running[name] = true
		}
	} else {
		return nil // can't tell what runs; touch nothing
	}
	names := make([]string, 0, len(running))
	for n := range running {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		job := winJobOfDomain(name)
		if job == "" || !reapable(job) {
			continue
		}
		if _, err := virsh(ctx, "destroy", name); err == nil {
			reaped = append(reaped, name)
		}
		_ = os.RemoveAll(filepath.Join(jobsDir, name))
	}
	entries, _ := os.ReadDir(jobsDir)
	for _, e := range entries {
		job := winJobOfDomain(e.Name())
		if job == "" {
			continue
		}
		if coordinatorJobID.MatchString(job) {
			if !reapable(job) {
				continue
			}
		} else if running[e.Name()] {
			continue // a `takt worker windows-run`, which cleans up after itself
		}
		_ = os.RemoveAll(filepath.Join(jobsDir, e.Name()))
	}
	return reaped
}

// keepWindowsImage builds the Windows image when this machine can run
// Windows VMs and has none, and a new one before the evaluation ends.
// The build runs as a process of its own, so it survives worker restarts.
func keepWindowsImage(ctx context.Context) {
	if !windowsVMsWanted() {
		return
	}
	for {
		maintainWindowsImage()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func maintainWindowsImage() {
	if _, bad := windowsHostProblem(); bad {
		return
	}
	dir, _ := windowsImageDir()
	building := winBuildRunning(dir)
	plan := planWindowsImage(time.Now(), currentWindowsImage(dir), readWinBuildState(dir), building)
	if !building {
		pruneWindowsImages(dir)
	}
	if !plan.Build {
		return
	}
	if free := freeGB(dir); free >= 0 && free < winMinFreeGB {
		return
	}
	if err := spawnWindowsImageBuild(dir); err != nil {
		fmt.Fprintf(os.Stderr, "takt worker: couldn't start the Windows image build: %v\n", err)
		return
	}
	fmt.Fprintf(os.Stderr, "takt worker: building the Windows image in %s\n", dir)
}

// spawnWindowsImageBuild starts `takt worker windows-image build` as a unit
// in takt-jobs.slice (or a session of its own without systemd).
func spawnWindowsImageBuild(dir string) error {
	exe, err := workerExecutable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if hasSystemdUser() {
		out, err := exec.Command("systemd-run", "--user", "--quiet", "--collect",
			"--unit=takt-windows-image", "--slice=takt-jobs.slice",
			"--property=RuntimeMaxSec=14400",
			"--setenv=TAKT_WINDOWS_IMAGE_DIR="+dir,
			"--description=Takt: build the Windows image",
			"--", exe, "worker", "windows-image", "build").CombinedOutput()
		if err != nil {
			return fmt.Errorf("systemd-run: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	cmd := exec.Command(exe, "worker", "windows-image", "build")
	cmd.Env = append(os.Environ(), "TAKT_WINDOWS_IMAGE_DIR="+dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// pruneWindowsImages deletes built images other than the current one once
// no Windows VM runs (a running job's overlay reads from its image).
func pruneWindowsImages(dir string) {
	entries, err := os.ReadDir(filepath.Join(dir, "images"))
	if err != nil {
		return
	}
	cur := currentWindowsImage(dir)
	if cur == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := virsh(ctx, "list", "--name")
	if err != nil {
		return
	}
	for _, n := range strings.Fields(out) {
		if strings.HasPrefix(n, "takt-win") {
			return
		}
	}
	for _, e := range entries {
		p := filepath.Join(dir, "images", e.Name())
		if p != cur.Dir {
			_ = os.RemoveAll(p)
		}
	}
}

var errWinBuildRunning = errors.New("a Windows image build is already running")
