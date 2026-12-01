//go:build !windows

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// A Mac runs Linux container jobs in one Linux VM that starts when a job
// needs it and stops after LinuxVMIdle without one. Its disk stays, so
// Docker images and build caches survive between runs; memory is only
// taken while Linux work runs. The Mac's takt cache, where its worker
// checks out each job, is shared into the VM at the same path, so the
// container mounts the checkout exactly as on a Linux worker.

// LinuxVMImage is the Tart image the Linux VM starts from.
var LinuxVMImage = "ghcr.io/cirruslabs/ubuntu:latest"

// The VM's size is what the Mac offers Linux jobs.
var (
	LinuxVMCPUs   = 6
	LinuxVMMemMB  = 8192
	LinuxVMDiskGB = 120
)

const (
	linuxVMAgent = "now.takt.linuxvm"
	vmShareTag   = "takt"
	vmShareMount = "/mnt/takt-share"
	vmTaktBin    = "/usr/local/bin/takt"
)

// linuxVMAvailable says whether this Mac can run Linux jobs in its VM:
// Tart is here and the VM, or the image it starts from, is downloaded.
func linuxVMAvailable() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	all := tartList("")
	return all[LinuxVMName] || tartHas(all, LinuxVMImage)
}

// linuxVMDocker is the Docker engine the Mac offers through its VM.
func linuxVMDocker() *model.DockerEngine {
	return &model.DockerEngine{Platform: "linux/" + runtime.GOARCH, CPUs: LinuxVMCPUs, MemMB: LinuxVMMemMB, Compose: true}
}

// runContainerInLinuxVM runs a container job in the Mac's Linux VM,
// starting it first if it isn't running.
func runContainerInLinuxVM(ctx context.Context, req ExecRequest, repoRoot string, out io.Writer) ExecResult {
	jobs := filepath.Join(linuxVMStateDir(), "jobs")
	_ = os.MkdirAll(jobs, 0o755)
	mark := filepath.Join(jobs, sanitizeUnit(req.JobID))
	// The marker names this process: a job stopped from outside (cancelled,
	// killed) never removes it, and the idle check drops it once it's gone.
	_ = os.WriteFile(mark, []byte(strconv.Itoa(os.Getpid())), 0o644)
	defer func() {
		_ = os.Remove(mark)
		touchLinuxVMActive()
	}()
	touchLinuxVMActive()
	if err := ensureLinuxVMRunning(ctx, out, req.CanaryVersion != ""); err != nil {
		return ExecResult{ExitCode: 1, InfraError: "Linux VM: " + err.Error()}
	}
	vmBin := vmTaktBin
	if req.CanaryVersion != "" {
		vmBin = vmTaktBin + "-canary" // never replaces the VM's live takt
	}
	req.SealedSecrets = "" // already opened into req.Env; it travels on stdin only
	// The VM has no link config of its own: it reaches the registry with the
	// Mac's, which travels on stdin only like the secrets.
	req.Registry = registryFor(req)
	payload, _ := json.Marshal(vmJobRequest{Request: req, RepoRoot: repoRoot, ObjectsDir: req.objectsDir})
	// The job's log comes back on stderr, its result alone on stdout.
	cmd := exec.CommandContext(ctx, tartBin(), "exec", "-i", LinuxVMName, vmBin, "worker", "vm-container")
	cmd.Stdin = strings.NewReader(string(payload))
	var result bytes.Buffer
	tail := &tailBuffer{max: 4096}
	cmd.Stdout = &result
	cmd.Stderr = io.MultiWriter(out, tail)
	err := cmd.Run()
	var res ExecResult
	if json.Unmarshal(result.Bytes(), &res) == nil {
		return res
	}
	if ctx.Err() != nil {
		return ExecResult{ExitCode: 124, InfraError: "timeout"}
	}
	msg := "no result from the VM"
	if err != nil {
		msg = err.Error()
	}
	return ExecResult{ExitCode: 1, InfraError: "Linux VM: " + msg + ": " + strings.TrimSpace(lastLines(tail.String(), 3))}
}

// ensureLinuxVMRunning creates the VM once, boots it if it's down, and makes
// sure the shared cache, Docker, and a takt matching this one are in it.
func ensureLinuxVMRunning(ctx context.Context, out io.Writer, canary bool) error {
	_ = os.MkdirAll(linuxVMStateDir(), 0o755)
	unlock := lockFile(filepath.Join(linuxVMStateDir(), "boot.lock"))
	defer unlock()
	if !tartList("local")[LinuxVMName] {
		fmt.Fprintf(out, "takt: creating the Linux VM from %s (once)\n", LinuxVMImage)
		if _, err := tart(ctx, "clone", LinuxVMImage, LinuxVMName); err != nil {
			return err
		}
		if _, err := tart(ctx, "set", LinuxVMName, "--cpu", fmt.Sprint(LinuxVMCPUs), "--memory", fmt.Sprint(LinuxVMMemMB), "--disk-size", fmt.Sprint(LinuxVMDiskGB)); err != nil {
			return err
		}
	}
	if !linuxVMAnswers(ctx) {
		fmt.Fprintln(out, "takt: starting the Linux VM")
		if err := startLinuxVMAgent(); err != nil {
			return err
		}
		deadline := time.Now().Add(4 * time.Minute)
		for !linuxVMAnswers(ctx) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the VM didn't answer within 4 minutes")
			}
			time.Sleep(2 * time.Second)
		}
	}
	return provisionLinuxVM(ctx, out, canary)
}

func linuxVMAnswers(ctx context.Context) bool {
	ectx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, err := tart(ectx, "exec", LinuxVMName, "true")
	return err == nil
}

// startLinuxVMAgent runs `tart run` in a LaunchAgent of its own, so the VM
// outlives worker restarts mid-job; stopping the VM boots the agent out.
//
// On a system install the worker is a LaunchDaemon of Takt's account, which
// has no GUI domain to put an agent in: it starts `tart run --no-graphics`
// as a session of its own (launchd ends only the daemon's process group, so
// the VM outlives a worker restart), its pid in the VM's state folder.
func startLinuxVMAgent() error {
	if _, sys := paths.SystemInstall(); sys {
		return startLinuxVMDetached()
	}
	home, _ := os.UserHomeDir()
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>run</string><string>--no-graphics</string><string>--dir=%s:%s</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>StandardOutPath</key><string>%s/Library/Logs/takt-linux-vm.log</string>
  <key>StandardErrorPath</key><string>%s/Library/Logs/takt-linux-vm.log</string>
</dict>
</plist>
`, linuxVMAgent, tartBin(), vmShareTag, paths.CacheDir(), LinuxVMName, home, home)
	path := filepath.Join(home, "Library", "LaunchAgents", linuxVMAgent+".plist")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(plist), 0o644); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+linuxVMAgent).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain, path).CombinedOutput(); err != nil {
		return fmt.Errorf("starting the VM: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func linuxVMPidFile() string { return filepath.Join(linuxVMStateDir(), "tart.pid") }

func startLinuxVMDetached() error {
	_ = os.MkdirAll(linuxVMStateDir(), 0o755)
	log, err := os.OpenFile(filepath.Join(linuxVMStateDir(), "vm.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(tartBin(), "run", "--no-graphics", "--dir="+vmShareTag+":"+paths.CacheDir(), LinuxVMName)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting the VM: %w", err)
	}
	_ = os.WriteFile(linuxVMPidFile(), []byte(fmt.Sprint(cmd.Process.Pid)), 0o644)
	go func() { _ = cmd.Wait() }() // reaped while this worker lives
	return nil
}

// linuxVMRunning says whether the Linux VM's `tart run` is up.
func linuxVMRunning() bool {
	if _, sys := paths.SystemInstall(); sys {
		return markerAlive(linuxVMPidFile())
	}
	return exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), linuxVMAgent)).Run() == nil
}

func stopLinuxVM() {
	if _, sys := paths.SystemInstall(); sys {
		_ = exec.Command(tartBin(), "stop", LinuxVMName).Run()
		_ = os.Remove(linuxVMPidFile())
		return
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+linuxVMAgent).Run()
}

// provisionLinuxVM mounts the shared cache at the Mac's own path, points
// the coordinator's name at its address, and installs Docker and this
// takt build when they're missing. It's quick when all is in place.
func provisionLinuxVM(ctx context.Context, out io.Writer, canary bool) error {
	cache := paths.CacheDir()
	var hostsLine string
	if cfg, err := loadLinkConfig(); err == nil {
		if u, err := url.Parse(cfg.URL); err == nil {
			if ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", u.Hostname()); err == nil && len(ips) > 0 {
				hostsLine = ips[0].String() + " " + u.Hostname() + " # takt"
			}
		}
	}
	script := provisionScript(cache, hostsLine, model.BuildVersion)
	if o, err := vmExec(ctx, LinuxVMName, script); err != nil {
		return fmt.Errorf("provisioning: %v %s", err, lastLines(o, 3))
	}
	// A canary runner is the staged build: it installs itself beside the
	// VM's live takt, from the staged folder, never over it.
	bin, versionFile, binPath := vmTaktBin, "/usr/local/lib/takt.version", "/bin/"
	if canary {
		bin, versionFile, binPath = vmTaktBin+"-canary", "/usr/local/lib/takt-canary.version", "/bin/canary/"
	}
	if o, _ := vmExec(ctx, LinuxVMName, "cat "+versionFile+" 2>/dev/null"); strings.TrimSpace(o) != model.BuildVersion {
		cfg, err := loadLinkConfig()
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "takt: installing takt %s in the Linux VM\n", model.BuildVersion)
		get := fmt.Sprintf("set -e; curl -fsSk --pinnedpubkey %s -o /tmp/takt.new %s%stakt-linux-%s; sudo install -m 755 /tmp/takt.new %s; echo %s | sudo tee %s >/dev/null",
			shellQuote(cfg.Pin), strings.TrimRight(cfg.URL, "/"), binPath, runtime.GOARCH, bin, shellQuote(model.BuildVersion), versionFile)
		if o, err := vmExec(ctx, LinuxVMName, get); err != nil {
			return fmt.Errorf("installing takt: %v %s", err, lastLines(o, 3))
		}
	}
	return nil
}

// provisionScript is the idempotent setup run in the VM on every boot.
func provisionScript(cache, hostsLine, version string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "sudo mkdir -p %s\n", vmShareMount)
	fmt.Fprintf(&b, "mountpoint -q %s || sudo mount -t virtiofs com.apple.virtio-fs.automount %s\n", vmShareMount, vmShareMount)
	// The checkout lives at the Mac's path; make that path the share here.
	fmt.Fprintf(&b, "sudo mkdir -p %s\n", shellQuote(filepath.Dir(cache)))
	fmt.Fprintf(&b, "[ -L %[1]s ] || sudo ln -sfn %[2]s %[1]s\n", shellQuote(cache), shellQuote(vmShareMount+"/"+vmShareTag))
	if hostsLine != "" {
		fmt.Fprintf(&b, "sudo sed -i '/# takt$/d' /etc/hosts && echo %s | sudo tee -a /etc/hosts >/dev/null\n", shellQuote(hostsLine))
	}
	b.WriteString(`if ! command -v docker >/dev/null || ! docker compose version >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  sudo apt-get update -q >/dev/null
  sudo apt-get install -yq docker.io docker-compose-v2 docker-buildx git curl >/dev/null
fi
sudo systemctl start docker
sudo chmod 666 /var/run/docker.sock
# Ubuntu lets only AppArmor-profiled programs create user namespaces;
# Bubblewrap and Chromium sandboxes in jobs need them.
if [ "$(sysctl -n kernel.apparmor_restrict_unprivileged_userns 2>/dev/null)" = 1 ]; then
  echo kernel.apparmor_restrict_unprivileged_userns=0 | sudo tee /etc/sysctl.d/60-takt-userns.conf >/dev/null
  sudo sysctl -q --system
fi
`)
	return b.String()
}

// markerAlive says whether the process a job marker names still runs.
func markerAlive(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false // an old marker without a process
	}
	return syscall.Kill(pid, 0) == nil
}

// stopIdleLinuxVM stops the VM once no job has used it for LinuxVMIdle.
// Job marks older than a day are leftovers of a crashed worker.
func stopIdleLinuxVM() {
	if runtime.GOOS != "darwin" {
		return
	}
	dir := linuxVMStateDir()
	entries, _ := os.ReadDir(filepath.Join(dir, "jobs"))
	for _, e := range entries {
		path := filepath.Join(dir, "jobs", e.Name())
		if markerAlive(path) {
			return // a job is running in it
		}
		_ = os.Remove(path)
	}
	info, err := os.Stat(filepath.Join(dir, "last-active"))
	if err != nil || time.Since(info.ModTime()) < LinuxVMIdle {
		return
	}
	if !linuxVMRunning() {
		return // not running
	}
	fmt.Fprintf(os.Stderr, "takt worker: stopping the Linux VM after %s without jobs\n", LinuxVMIdle)
	stopLinuxVM()
}

// runVMContainer is `takt worker vm-container` inside the Linux VM: it runs
// one container job the host handed over on stdin. A Mac shares its
// checkout into the VM; a Windows machine names its mirror instead, and
// the job is checked out here, on the VM's own disk, and its artifacts
// copied back.
func runVMContainer() int {
	var vr vmJobRequest
	raw, err := io.ReadAll(os.Stdin)
	if err != nil || json.Unmarshal(raw, &vr) != nil {
		fmt.Fprintln(os.Stderr, "worker vm-container: invalid request on stdin")
		return 2
	}
	ctx := context.Background()
	if t := vr.Request.TimeoutSec; t > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(t)*time.Second)
		defer cancel()
	}
	res := runVMJob(ctx, vr, os.Stderr)
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

// runVMJob runs vr's job in its container, checking it out first when the
// host named its mirror, and copies its artifacts back after.
func runVMJob(ctx context.Context, vr vmJobRequest, out io.Writer) ExecResult {
	req := vr.Request
	req.objectsDir = vr.ObjectsDir
	repoRoot := vr.RepoRoot
	if vr.Mirror != "" {
		root, objects, err := gitship.WorkerClone("", req.RepoID, vr.Mirror, req.SnapshotRef, req.JobID)
		if err != nil {
			return ExecResult{ExitCode: 1, InfraError: "git checkout in the Linux VM: " + err.Error()}
		}
		defer os.RemoveAll(root) // the VM's disk keeps no checkouts; artifacts go back first
		if err := gitship.SetBase("", req.RepoID, vr.Mirror, req.BaseRef, req.BaseBranch, root); err != nil {
			fmt.Fprintf(out, "takt: no origin/%s in this checkout: %v\n", req.BaseBranch, err)
		}
		repoRoot, req.objectsDir = root, objects
		req.WorkDir = jobWorkDir(root, req.WorkSubdir)
	}
	res := runInContainerFn(ctx, req, repoRoot, out)
	if vr.ArtifactsTo != "" && len(req.Artifacts) > 0 {
		if n, err := copyArtifacts(repoRoot, vr.ArtifactsTo, req.Artifacts); err != nil {
			fmt.Fprintf(out, "takt: copying artifacts out of the Linux VM: %v\n", err)
		} else if n > 0 {
			fmt.Fprintf(out, "takt: copied %d artifact file(s) out of the Linux VM\n", n)
		}
	}
	return res
}

// runInContainerFn runs a job in its container; tests replace it.
var runInContainerFn = runInContainer

// A Mac's Linux VM shares its checkout; WSL is Windows' (linuxvm_windows.go).
func runContainerInWSL(context.Context, ExecRequest, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "WSL runs only on Windows"}
}

func probeLinuxVMHost(bool) *model.HostCheck { return nil }
