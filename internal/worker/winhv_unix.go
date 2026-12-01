//go:build !windows

package worker

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// A Unix host runs Windows VMs as transient domains in the user's libvirt
// session, on KVM (winvm.go). A Windows host runs QEMU itself
// (winhv_windows.go).

var libvirtURI = "qemu:///session"

// windowsVMsCapable says whether this machine could run Windows VMs: Linux
// on x86_64 with KVM.
func windowsVMsCapable() bool {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return false
	}
	_, err := os.Stat("/dev/kvm")
	return err == nil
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

// hostWindowsVMProblem says what this KVM host still needs for Windows VMs.
func hostWindowsVMProblem() (model.ReadyItem, bool) { return winHostItem(checkWindowsHost()) }

// winBuildProblem says why this host can't build the Windows image, or nil.
func winBuildProblem() error {
	if c := checkWindowsHost(); len(c.Missing) > 0 || !c.KVMWritable {
		item, _ := winHostItem(c)
		return fmt.Errorf("%s: %s", item.Detail, item.Fix)
	}
	return nil
}

// qemuImg is the qemu-img this host runs.
func qemuImg() string { return "qemu-img" }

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
		args := []string{"--user", "--quiet", "--collect", "--unit=takt-libvirt",
			"--slice=takt-jobs.slice", "--description=libvirt for Takt's Windows VMs"}
		for _, kv := range paths.Overrides() {
			args = append(args, "--setenv="+kv)
		}
		_ = exec.Command("systemd-run", append(args, "--", daemon)...).Run()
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

// libvirtHV runs Windows VMs as transient domains in the user's libvirt
// session (qemu:///session: no root daemon, no libvirt group).
type libvirtHV struct{}

var winHV winHypervisor = libvirtHV{}

func (libvirtHV) Start(ctx context.Context, d winDomain, dir string) error {
	ensureLibvirtSession()
	xmlPath := filepath.Join(dir, "domain.xml")
	if err := os.WriteFile(xmlPath, []byte(d.XML()), 0o600); err != nil {
		return err
	}
	if _, err := virsh(ctx, "create", xmlPath); err != nil {
		return err
	}
	if err := adoptVMScope(d.Name, d.MemMB); err != nil {
		fmt.Fprintf(os.Stderr, "takt: %s stays in libvirt's cgroup: %v\n", d.Name, err)
	}
	return nil
}

func (libvirtHV) Destroy(ctx context.Context, name string) error {
	_, err := virsh(ctx, "destroy", name)
	return err
}

func (libvirtHV) List(ctx context.Context) ([]string, error) {
	out, err := virsh(ctx, "list", "--name")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func (libvirtHV) SendKey(ctx context.Context, name, key string) error {
	_, err := virsh(ctx, "send-key", name, key)
	return err
}

func (libvirtHV) Usable() bool { return lookTool("virsh") }

func (libvirtHV) LogHint(name string) string {
	return "its log is in ~/.cache/libvirt/qemu/log/" + name + ".log"
}

// tryLockFile takes f's exclusive lock without waiting, and says whether it did.
func tryLockFile(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func unlockFile(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// allocatedBytes is how much of a disk image is written so far.
func allocatedBytes(p string) int64 {
	var st syscall.Stat_t
	if syscall.Stat(p, &st) != nil {
		return 0
	}
	return st.Blocks * 512
}

// startDetached starts cmd in a session of its own, so it outlives this
// process, and lets it go.
func startDetached(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// stopProcess asks pid to stop (SIGTERM), or kills it (SIGKILL).
func stopProcess(pid int, kill bool) {
	if kill {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
}

// runNativeWindowsJob runs a job natively on Windows (winnative_windows.go).
func runNativeWindowsJob(context.Context, ExecRequest, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "native Windows jobs run only on Windows"}
}

// hideConsole: only Windows opens console windows.
func hideConsole(*exec.Cmd) {}

// winHostPullsOnly says this host only ever pulls the Windows image: a KVM
// host may build it.
const winHostPullsOnly = false

// probeWindowsVMHost is for Windows hosts (winhv_windows.go); what a KVM
// host still needs is a readiness note.
func probeWindowsVMHost(bool) *model.HostCheck { return nil }
