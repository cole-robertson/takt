//go:build windows

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"takt.now/takt/internal/paths"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"takt.now/takt/internal/model"
)

// A Windows host runs its Windows VMs as QEMU processes of its own on the
// Windows Hypervisor Platform (WHPX), which Windows 11 Home has as an
// optional feature: no Hyper-V manager, no libvirt, no administrator once
// the feature is on and QEMU is installed. Each VM is a QEMU process the
// worker starts outside its own Job Object, so it outlives a worker
// restart, and records in the image directory's vms folder (its pid and
// start time), which is how the host lists, destroys and reaps its VMs by
// name, as libvirt does on Linux. The host pulls the fleet's image from the
// coordinator's registry; a Linux host with KVM builds it.

// windowsVMsCapable says whether this machine could run Windows VMs: an
// x86_64 Windows machine (what it still lacks, windowsHostProblem says),
// other than a Windows job's own VM.
func windowsVMsCapable() bool {
	return runtime.GOARCH == "amd64" && os.Getenv(ephemeralEnv) == ""
}

// whpxCacheTTL is how long a reading of the host is reused: finding QEMU
// and asking Windows about its hypervisor take a moment, and what they find
// changes only when someone installs something and restarts.
const whpxCacheTTL = 5 * time.Minute

var (
	whpxMu   sync.Mutex
	whpxAt   time.Time
	whpxLast whpxHost
)

// detectWHPXHost reads what this host has for Windows VMs, at most every
// few minutes, kept in the worker's memory.
func detectWHPXHost() whpxHost { return detectWHPXHostFresh(false) }

// detectWHPXHostFresh is detectWHPXHost; fresh reads the host again now
// (check again, after someone ran the fix).
func detectWHPXHostFresh(fresh bool) whpxHost {
	whpxMu.Lock()
	defer whpxMu.Unlock()
	if !fresh && !whpxAt.IsZero() && time.Since(whpxAt) < whpxCacheTTL {
		return whpxLast
	}
	whpxLast, whpxAt = readWHPXHost(), time.Now()
	return whpxLast
}

func readWHPXHost() whpxHost {
	var h whpxHost
	h.Platform, h.Hypervisor = whpxPresent()
	if !h.Hypervisor {
		h.OtherHypervisor, h.FirmwareVirt, h.Known = virtFlags()
	}
	_, system := paths.SystemInstall()
	cands := qemuCandidatesFor(os.Getenv, system)
	if p, err := exec.LookPath("qemu-system-x86_64"); err == nil && !(system && inAProfile(p, filepath.Join(os.Getenv("SystemDrive")+`\`, "Users"))) {
		cands = append(cands, p)
	}
	for _, p := range cands {
		if p = resolveCurrent(p); fileExists(p) {
			h.QEMU = p
			break
		}
	}
	if h.QEMU != "" {
		dir := filepath.Dir(h.QEMU)
		if img := filepath.Join(dir, "qemu-img.exe"); fileExists(img) {
			h.QEMUImg = img
		}
		for _, fw := range qemuFirmwareCandidates(dir) {
			if fileExists(fw[0]) && fileExists(fw[1]) {
				h.Code, h.Vars = fw[0], fw[1]
				break
			}
		}
		h.QEMUWHPX = qemuHasWHPX(h.QEMU)
	}
	_, err := exec.LookPath("winget")
	// Takt's own account (a system install's service) has no winget of
	// its own, but the administrator who installs QEMU for it does: the
	// fix it gives is winget's, the installer's own.
	h.Winget = err == nil || system
	_, err = exec.LookPath("scoop")
	h.Scoop = err == nil || fileExists(filepath.Join(os.Getenv("USERPROFILE"), "scoop", "shims", "scoop.cmd"))
	return h
}

// resolveCurrent is p with a Scoop "current" junction in its folder
// replaced by the version folder it points at. Windows may refuse to go
// through a junction ("an untrusted mount point", for a program started
// over SSH, say), and the version folder is QEMU's real place anyway.
func resolveCurrent(p string) string {
	dir := filepath.Dir(p)
	if filepath.Base(dir) != "current" {
		return p
	}
	target, err := os.Readlink(dir)
	if err != nil {
		return p
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dir), target)
	}
	return filepath.Join(target, filepath.Base(p))
}

// whpxPresent asks the Windows Hypervisor Platform whether its hypervisor
// runs (WHvGetCapability with WHvCapabilityCodeHypervisorPresent), which
// any user may. platform is false when its DLL isn't there: the optional
// feature is off.
func whpxPresent() (platform, hypervisor bool) {
	dll := windows.NewLazySystemDLL("WinHvPlatform.dll")
	if dll.Load() != nil {
		return false, false
	}
	proc := dll.NewProc("WHvGetCapability")
	if proc.Find() != nil {
		return true, false
	}
	var present, written uint32
	r, _, _ := proc.Call(0, uintptr(unsafe.Pointer(&present)), unsafe.Sizeof(present), uintptr(unsafe.Pointer(&written)))
	return true, r == 0 && present != 0
}

// virtFlags asks Windows (CIM, which needs no administrator) whether a
// hypervisor runs and whether the firmware has virtualization on. Windows
// reports the firmware's setting as off while a hypervisor runs, so that
// is only worth reading when none does.
func virtFlags() (hypervisor, firmware, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"$c = Get-CimInstance Win32_ComputerSystem; $p = Get-CimInstance Win32_Processor | Select-Object -First 1; \"$($c.HypervisorPresent)|$($p.VirtualizationFirmwareEnabled)\"")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	out, err := cmd.Output()
	if err != nil {
		return false, false, false
	}
	return parseVirtFlags(string(out))
}

// qemuHasWHPX says whether qemu lists whpx among its accelerators.
func qemuHasWHPX(qemu string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, qemu, "-accel", "help")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, a := range qemuAccelerators(string(out)) {
		if a == "whpx" {
			return true
		}
	}
	return false
}

// hostWindowsVMProblem says what this host still needs for Windows VMs,
// with what fixes it.
func hostWindowsVMProblem() (model.ReadyItem, bool) {
	missing, fix := detectWHPXHost().problem()
	if missing == "" {
		return model.ReadyItem{}, false
	}
	return model.ReadyItem{What: "Windows VMs", Detail: missing, Fix: fix}, true
}

// probeWindowsVMHost is what the coordinator learns about running Windows
// VMs here: what is missing, and the fix, which the machine's Windows VMs
// setting shows while it can't be turned on.
func probeWindowsVMHost(fresh bool) *model.HostCheck {
	if !windowsVMsCapable() {
		return nil
	}
	missing, fix := detectWHPXHostFresh(fresh).problem()
	return &model.HostCheck{Missing: missing, Fix: fix}
}

// winBuildProblem: a Windows host never builds the image (its build needs
// libvirt to press keys at the install disc's prompt); it pulls the one a
// Linux host built.
func winBuildProblem() error {
	return errors.New("a Windows host doesn't build the Windows image: a Linux host with KVM builds it and shares it through the coordinator's registry")
}

// winHostPullsOnly says this host only ever pulls the Windows image.
const winHostPullsOnly = true

// qemuImg is the qemu-img beside this host's QEMU.
func qemuImg() string {
	if p := detectWHPXHost().QEMUImg; p != "" {
		return p
	}
	return "qemu-img"
}

// findOVMF is the UEFI firmware QEMU for Windows ships.
func findOVMF() (code, vars string, ok bool) {
	h := detectWHPXHost()
	return h.Code, h.Vars, h.Code != "" && h.Vars != ""
}

// freeGB is the free space of the disk dir is on (or will be), or -1.
func freeGB(dir string) int {
	for d := dir; ; d = filepath.Dir(d) {
		if p, err := windows.UTF16PtrFromString(d); err == nil {
			var free, total, totalFree uint64
			if windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree) == nil {
				return int(free >> 30)
			}
		}
		if d == filepath.Dir(d) {
			return -1
		}
	}
}

// allocatedBytes is how much of a disk image is written so far: its size,
// as QEMU for Windows writes qcow2 files that aren't sparse.
func allocatedBytes(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

// The lock a build or a pull holds is on one byte far past the end of its
// file, so the pid written at its start stays readable to everyone.
const lockOffsetHigh = 0x7fffffff

// tryLockFile takes f's exclusive lock without waiting, and says whether it did.
func tryLockFile(f *os.File) bool {
	ol := windows.Overlapped{OffsetHigh: lockOffsetHigh}
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol) == nil
}

func unlockFile(f *os.File) {
	ol := windows.Overlapped{OffsetHigh: lockOffsetHigh}
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}

// hideConsole has cmd start with no console window: the worker has none,
// so each console program it runs would open one on the desktop.
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}

// startDetached starts cmd with no window, outside the worker's Job Object
// when it may leave it, so it outlives a worker restart, and lets it go.
func startDetached(cmd *exec.Cmd) error {
	first := true
	started, err := startOwn(func() *exec.Cmd {
		if first {
			first = false
			return cmd
		}
		again := exec.Command(cmd.Path, cmd.Args[1:]...)
		again.Dir, again.Env, again.Stdout, again.Stderr = cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr
		return again
	}, 0)
	if err != nil {
		return err
	}
	return started.Process.Release()
}

// startOwn starts the command newCmd makes in a process group of its own
// with no window, with extra creation flags, outside the worker's Job
// Object when it may leave it (else in it: a second command, as one that
// failed to start can't start again).
func startOwn(newCmd func() *exec.Cmd, extra uint32) (*exec.Cmd, error) {
	flags := createNewProcessGroup | createNoWindow | extra
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | createBreakawayFromJob}
	if err := cmd.Start(); err == nil {
		return cmd, nil
	}
	cmd = newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
	return cmd, cmd.Start()
}

// stopProcess ends pid: Windows has no polite signal for a process with no
// window, so both ways terminate it.
func stopProcess(pid int, _ bool) {
	if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
		_ = windows.TerminateProcess(h, 1)
		windows.CloseHandle(h)
	}
}

// winVMPriority is the priority class a VM starts at, as a native job's
// processes run: below normal, idle in Interactive mode.
var winVMPriority uint32 = windows.BELOW_NORMAL_PRIORITY_CLASS

// prepareJobSlices sets the priority of the VMs this process starts.
func prepareJobSlices(interactive bool) {
	winVMPriority = windows.BELOW_NORMAL_PRIORITY_CLASS
	if interactive {
		winVMPriority = windows.IDLE_PRIORITY_CLASS
	}
}

func ensureJobSlices() {}

// holdAwakeWhileVMsWork keeps Windows from sleeping by its own idle timer
// while this host does Windows VM work: a VM runs (a job's, its image's test
// boot, a project's setup) or the image is being pulled or shared. A native
// job holds the machine awake from its own runner, but a job's VM has no
// process of Takt's on the host once `windows-vm start` returns: a laptop
// fell asleep half a minute into a job, and its VM's worker never dialed
// in. The request is a power request on a thread of the worker's, like a
// native job's; it changes no power setting.
func holdAwakeWhileVMsWork(ctx context.Context) {
	release := func() {}
	held := false
	defer func() { release() }()
	for {
		busy := winBuildRunning(windowsImageDir())
		if !busy {
			lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			names, err := winHV.List(lctx)
			cancel()
			busy = err == nil && len(names) > 0
		}
		switch {
		case busy && !held:
			release, held = keepSystemAwake(), true
		case !busy && held:
			release()
			release, held = func() {}, false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// holdAwakeWhile keeps this host awake until the func it returns runs.
func holdAwakeWhile() func() { return keepSystemAwake() }

// qemuHV runs Windows VMs as QEMU processes on the Windows Hypervisor Platform.
type qemuHV struct{}

var winHV winHypervisor = qemuHV{}

// qemuVM is a VM's record: the QEMU process that runs it.
type qemuVM struct {
	Name    string    `json:"name"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Dir     string    `json:"dir"`
}

func qemuVMsDir() string { return filepath.Join(windowsImageDir(), "vms") }

func qemuVMPath(name string) string { return filepath.Join(qemuVMsDir(), sanitizeUnit(name)+".json") }

func readQEMUVM(name string) (qemuVM, bool) {
	var vm qemuVM
	raw, err := os.ReadFile(qemuVMPath(name))
	return vm, err == nil && json.Unmarshal(raw, &vm) == nil && vm.PID > 0
}

// alive says whether vm's QEMU still runs: the process is there, started
// when the record says (not another that reused the pid), and is QEMU.
func (vm qemuVM) alive() bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(vm.PID))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil || code != 259 { // STILL_ACTIVE
		return false
	}
	if d := processStart(vm.PID).Sub(vm.Started); d < -time.Second || d > time.Second {
		return false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:n]))), "qemu-system")
}

func (qemuHV) Start(ctx context.Context, d winDomain, dir string) error {
	h := detectWHPXHost()
	if missing, fix := h.problem(); missing != "" {
		return fmt.Errorf("%s (fix: %s)", missing, fix)
	}
	if err := os.MkdirAll(qemuVMsDir(), 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(dir, "qemu.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cmd, err := startOwn(func() *exec.Cmd {
		c := exec.Command(h.QEMU, qemuArgs(d)...)
		c.Dir, c.Stdout, c.Stderr = dir, log, log
		return c
	}, winVMPriority)
	log.Close()
	if err != nil {
		return fmt.Errorf("start QEMU: %w", err)
	}
	vm := qemuVM{Name: d.Name, PID: cmd.Process.Pid, Started: processStart(cmd.Process.Pid), Dir: dir}
	raw, _ := json.Marshal(vm)
	if err := os.WriteFile(qemuVMPath(d.Name), raw, 0o600); err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	// QEMU gives up at once when it can't start the VM (the SSH port taken
	// meanwhile, WHPX refusing it): wait a moment to tell.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	select {
	case <-exited:
		_ = os.Remove(qemuVMPath(d.Name))
		out, _ := os.ReadFile(logPath)
		return fmt.Errorf("QEMU stopped at once: %s", strings.TrimSpace(lastLines(string(out), 3)))
	case <-ctx.Done():
		_ = qemuHV{}.Destroy(context.Background(), d.Name)
		return ctx.Err()
	case <-time.After(3 * time.Second):
	}
	return nil
}

func (qemuHV) Destroy(_ context.Context, name string) error {
	vm, ok := readQEMUVM(name)
	if !ok {
		return fmt.Errorf("no VM %s", name)
	}
	defer os.Remove(qemuVMPath(name))
	if !vm.alive() {
		return fmt.Errorf("VM %s isn't running", name)
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(vm.PID))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 1); err != nil {
		return err
	}
	// Its disks are free to delete once it is gone.
	_, _ = windows.WaitForSingleObject(h, 30_000)
	return nil
}

func (qemuHV) List(context.Context) ([]string, error) {
	entries, err := os.ReadDir(qemuVMsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(qemuVMsDir(), e.Name()))
		var vm qemuVM
		if err != nil || !strings.HasSuffix(e.Name(), ".json") || json.Unmarshal(raw, &vm) != nil {
			continue
		}
		if vm.alive() {
			names = append(names, vm.Name)
		} else {
			_ = os.Remove(filepath.Join(qemuVMsDir(), e.Name())) // it shut down
		}
	}
	return names, nil
}

func (qemuHV) SendKey(context.Context, string, string) error {
	return errors.New("pressing keys in a VM needs libvirt; Windows hosts don't build the Windows image")
}

func (qemuHV) Usable() bool { return detectWHPXHost().QEMU != "" }

func (qemuHV) LogHint(string) string { return "QEMU's log is qemu.log in its directory" }
