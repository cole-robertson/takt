//go:build !windows

package worker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"golang.org/x/crypto/ssh"
)

// A project's Windows image: what its takt.yml says its Windows jobs need
// (windows.setup, a PowerShell script, and windows.env), installed once on
// top of the fleet's base image. The first job of the project on a KVM host
// builds it: a VM boots from the base image, runs the setup step by step
// (PATH read again from the registry between steps, so what one step
// installs is there for the next), shuts down, and its disk stays as a
// qcow2 overlay of the base image, keyed by a hash of the setup, the env
// and the base image's version. Every job of the project then boots a
// fresh throwaway overlay on top of it. When more than one host runs
// Windows VMs, the host that built it shares it through the coordinator's
// registry and the others pull it instead. A setup that fails fails the
// job with its log, and isn't run again until the setup or the base image
// changes (a new key). Old images go by the disk policy (disk_unix.go).

const (
	// winProjectMinFreeGB is what building a project image needs free:
	// installers such as Visual Studio's Build Tools write several GB, and
	// download as much again.
	winProjectMinFreeGB = 40
)

// winProjectImage is a built project image: dir/projects/<key>/project.json.
type winProjectImage struct {
	Key      string    `json:"key"`
	Project  string    `json:"project"`
	Base     string    `json:"base"` // winBaseVersion of the image it is an overlay of
	BuiltAt  time.Time `json:"built_at"`
	SetupSec float64   `json:"setup_sec,omitempty"`
	Steps    int       `json:"steps"`
	Pulled   bool      `json:"pulled,omitempty"` // from the registry, built elsewhere
}

// winSetupFailure is a setup that failed: dir/projects/<key>/failed.json.
type winSetupFailure struct {
	Key     string    `json:"key"`
	Project string    `json:"project"`
	Base    string    `json:"base"`
	At      time.Time `json:"at"`
	Step    int       `json:"step"`
	Steps   int       `json:"steps"`
	Code    int       `json:"code"`
	What    string    `json:"what,omitempty"`
	Log     string    `json:"log,omitempty"` // the setup's last lines
}

// winProjectSpec is what a job asks of its project's image.
type winProjectSpec struct {
	Project string
	Setup   string
	Env     []string // NAME=value
	Host    string   // this host's name in the fleet, for the log
	Cores   int
	MemMB   int
	// Fresh runs a setup that failed before again (takt run --no-cache).
	Fresh bool
	// JobID and Attempt name the job attempt whose start builds the
	// image: its setup VM is that attempt's, and goes when it ends.
	JobID   string
	Attempt int
}

// winSetupDomain names the setup VM a job attempt boots to build its
// project's image; the reaper reads the attempt back from it.
func winSetupDomain(jobID string, attempt int) string {
	return fmt.Sprintf("%s%s-r%d", winSetupPrefix, sanitizeUnit(jobID), attempt)
}

// windowsSetupBuilding says whether a project image is being built here:
// a worker update waits for it, rather than end the build with the worker.
func windowsSetupBuilding() bool {
	if !windowsVMsCapable() {
		return false
	}
	entries, _ := os.ReadDir(winProjectsDir(windowsImageDir()))
	for _, e := range entries {
		if e.IsDir() && winProjectLocked(filepath.Join(winProjectsDir(windowsImageDir()), e.Name())) {
			return true
		}
	}
	return false
}

// winSetupFailureTTL is how long a failed setup is remembered: a failure
// from a download or a mirror that was down doesn't hold its project for
// longer than a day.
const winSetupFailureTTL = 24 * time.Hour

// rememberedFailure is pdir's failed setup, unless it is past
// winSetupFailureTTL or the job asks for a fresh run, which forget it.
func rememberedFailure(pdir string, fresh bool, now time.Time) *winSetupFailure {
	f := readWinSetupFailure(pdir)
	if f != nil && (fresh || now.Sub(f.At) > winSetupFailureTTL) {
		_ = os.Remove(filepath.Join(pdir, "failed.json"))
		return nil
	}
	return f
}

// winBaseVersion names a base image across the fleet: a pulled copy keeps
// the build's time, so every host that has the same image says the same.
func winBaseVersion(base winImage) string {
	return fmt.Sprintf("f%d-%s", base.Format, base.BuiltAt.UTC().Format("20060102T150405Z"))
}

// normalizeSetup is the setup as its hash sees it: line endings and
// trailing blanks don't change what it does.
func normalizeSetup(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\r")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// winProjectKey keys a project image: the script its setup VM runs (the
// project's setup and env, and what Takt runs around them, so a fix there
// builds images again, a failed setup included) and its base.
func winProjectKey(setup string, env []string, base winImage) string {
	h := sha256.New()
	fmt.Fprintf(h, "takt windows project image\x00%s\x00%s", winBaseVersion(base), winSetupScript(splitSetupSteps(setup), env))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// splitSetupSteps cuts a setup script into its steps: one a line, except
// that a line continues while a bracket, a parenthesis or a here-string is
// open, or it ends with a backtick, a pipe or a comma. Blank lines and
// comments between steps aren't steps.
func splitSetupSteps(script string) []string {
	var steps, cur []string
	depth := 0
	here := "" // the here-string's closing quote: "@ or '@
	for _, line := range strings.Split(normalizeSetup(script), "\n") {
		t := strings.TrimSpace(line)
		if len(cur) == 0 && (t == "" || strings.HasPrefix(t, "#")) {
			continue
		}
		cur = append(cur, line)
		if here != "" {
			if strings.HasPrefix(t, here) {
				here = ""
			}
		} else {
			d, h := psLineDepth(line)
			depth += d
			here = h
		}
		if depth > 0 || here != "" || strings.HasSuffix(t, "`") || strings.HasSuffix(t, "|") || strings.HasSuffix(t, ",") {
			continue
		}
		steps = append(steps, strings.Join(cur, "\n"))
		cur, depth = nil, 0
	}
	if len(cur) > 0 {
		steps = append(steps, strings.Join(cur, "\n"))
	}
	return steps
}

// psLineDepth is how far a PowerShell line opens brackets, outside quotes
// and comments, and the closing of a here-string it opens at its end.
func psLineDepth(line string) (int, string) {
	depth := 0
	var quote rune
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case quote != 0:
			if c == '`' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '@' && i+1 < len(rs) && (rs[i+1] == '"' || rs[i+1] == '\'') && strings.TrimSpace(string(rs[i+2:])) == "":
			return depth, string(rs[i+1]) + "@"
		case c == '"' || c == '\'':
			quote = c
		case c == '`':
			i++
		case c == '#':
			return depth, ""
		case c == '{' || c == '(' || c == '[':
			depth++
		case c == '}' || c == ')' || c == ']':
			depth--
		}
	}
	return depth, ""
}

// winPreSetup is what the setup VM runs before the project's steps: a
// PowerShell that stops at the first error, and winget made usable. It is
// part of every image's key: changing it builds images, and runs failed
// setups, again.
var winPreSetup = `$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
trap { Write-Output ("takt: " + $_); exit 1 }
function Update-TaktPath {
  $env:Path = (@([Environment]::GetEnvironmentVariable('Path', 'Machine'), [Environment]::GetEnvironmentVariable('Path', 'User')) | Where-Object { $_ }) -join ';'
}
# winget is registered for a user at an interactive logon, which this VM
# never has: register it for this one.
if (-not (Get-Command winget -ErrorAction SilentlyContinue)) {
  try { Add-AppxPackage -RegisterByFamilyName -MainPackage Microsoft.DesktopAppInstaller_8wekyb3d8bbwe -ErrorAction Stop } catch { Write-Output ("takt: winget isn't available: " + $_) }
}
# Nor has it the index of winget's own source, without which every search
# fails with "Data required by the source is missing" (0x8a15000f).
try {
  $src = Join-Path $env:TEMP 'winget-source.msix'
  Invoke-WebRequest -UseBasicParsing -Uri https://cdn.winget.microsoft.com/cache/source.msix -OutFile $src
  Add-AppxPackage -Path $src -ErrorAction Stop
  Remove-Item $src
} catch { Write-Output ("takt: couldn't install winget's source index: " + $_) }
if (Get-Command winget -ErrorAction SilentlyContinue) {
  # The Store's source asks for its agreement and the machine's region on
  # first use, which no one answers here: setups install from winget's own.
  winget source remove --name msstore --disable-interactivity *> $null
  winget source update --name winget --disable-interactivity
  $global:LASTEXITCODE = 0
}
`

// winSetupMarker starts the line the setup script prints as each step
// begins; the host turns it into progress in the job's log.
const winSetupMarker = "##takt-setup-step "

// winSetupScript is the PowerShell script a setup VM runs: the env set for
// the machine (so every job's process has it) and for the steps, winget
// made usable, then each step, stopping at the first that fails, with PATH
// read again after each.
func winSetupScript(steps, env []string) string {
	env = append([]string(nil), env...)
	sort.Strings(env)
	var b strings.Builder
	b.WriteString(winPreSetup)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		fmt.Fprintf(&b, "[Environment]::SetEnvironmentVariable(%s, %s, 'Machine')\n$env:%s = %s\n", psQuote(k), psQuote(v), k, psQuote(v))
	}
	b.WriteString("Update-TaktPath\n")
	for i, s := range steps {
		fmt.Fprintf(&b, "Write-Output '%s%d'\n$global:LASTEXITCODE = 0\n%s\nif ($LASTEXITCODE) { exit $LASTEXITCODE }\nUpdate-TaktPath\n", winSetupMarker, i+1, s)
	}
	b.WriteString("exit 0\n")
	return b.String()
}

// setupProgress turns the setup's step markers into lines in the job's
// log, says every few minutes that a long step is still going, and keeps
// the step a failure happened in and the output's last lines.
type setupProgress struct {
	out   io.Writer
	label string // "building chalk's Windows image for ruby_llm"
	steps []string
	every time.Duration

	mu    sync.Mutex
	line  []byte
	step  int
	since time.Time
	tail  []string
	stop  chan struct{}
}

func newSetupProgress(out io.Writer, label string, steps []string, every time.Duration) *setupProgress {
	p := &setupProgress{out: out, label: label, steps: steps, every: every, since: time.Now(), stop: make(chan struct{})}
	go p.tick()
	return p
}

func (p *setupProgress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range b {
		p.line = append(p.line, c)
		if c == '\n' {
			p.flush()
		}
	}
	return len(b), nil
}

// flush handles the line so far; p.mu is held.
func (p *setupProgress) flush() {
	l := string(p.line)
	p.line = p.line[:0]
	t := strings.TrimRight(l, "\r\n")
	if n, ok := strings.CutPrefix(t, winSetupMarker); ok {
		p.step, _ = strconv.Atoi(n)
		p.since = time.Now()
		fmt.Fprintf(p.out, "takt: %s (setup step %d of %d): %s\n", p.label, p.step, len(p.steps), p.what(p.step))
		return
	}
	_, _ = io.WriteString(p.out, l)
	if strings.TrimSpace(t) != "" {
		p.tail = append(p.tail, t)
		if len(p.tail) > 60 {
			p.tail = p.tail[len(p.tail)-60:]
		}
	}
}

// what is step n's first line, short.
func (p *setupProgress) what(n int) string {
	if n < 1 || n > len(p.steps) {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(p.steps[n-1]), "\n")
	if len(first) > 100 {
		first = first[:97] + "..."
	}
	return first
}

func (p *setupProgress) tick() {
	if p.every <= 0 {
		return
	}
	t := time.NewTicker(p.every)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.mu.Lock()
			if p.step > 0 {
				fmt.Fprintf(p.out, "takt: %s: still on setup step %d of %d after %s\n", p.label, p.step, len(p.steps), time.Since(p.since).Round(time.Minute))
			}
			p.mu.Unlock()
		}
	}
}

// done ends the ticker and returns the step reached and the last lines.
func (p *setupProgress) done() (int, string) {
	close(p.stop)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.line) > 0 {
		p.line = append(p.line, '\n')
		p.flush()
	}
	return p.step, strings.Join(p.tail, "\n")
}

// winSetupVM is a VM booted from the base image to set a project image up.
type winSetupVM interface {
	// Run runs the setup script, its output to out, and returns its exit
	// code; err is for the VM, not the script.
	Run(ctx context.Context, script string, out io.Writer) (int, error)
	// Finish shuts Windows down cleanly and waits for the VM to go, so its
	// disk has everything.
	Finish(ctx context.Context) error
	// Close destroys the VM, whatever its state.
	Close()
}

// bootSetupVM boots a VM from base with its disk at overlay (created
// here); tests replace it.
var bootSetupVM = func(ctx context.Context, base winImage, name, dir, overlay string, cores, memMB int) (winSetupVM, error) {
	vm, err := bootWinVM(ctx, base, name, dir, overlay, "writeback", cores, memMB, nil)
	if err != nil {
		return nil, err
	}
	cl, err := waitWinSSH(ctx, vm.port, base.key(), base.HostKey, 5*time.Minute, nil)
	if err != nil {
		vm.stop()
		return nil, fmt.Errorf("the setup VM didn't answer over SSH: %w", err)
	}
	return &sshSetupVM{vm: vm, cl: cl}, nil
}

type sshSetupVM struct {
	vm *winVM
	cl *ssh.Client
}

func (s *sshSetupVM) Run(ctx context.Context, script string, out io.Writer) (int, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte(strings.ReplaceAll(script, "\n", "\r\n"))
	_ = tw.WriteHeader(&tar.Header{Name: "takt/project-setup.ps1", Mode: 0o644, Size: int64(len(body)), ModTime: time.Now()})
	_, _ = tw.Write(body)
	_ = tw.Close()
	if _, err := winRunOutput(ctx, s.cl, `tar -xf - -C C:/`, &buf); err != nil {
		return 1, fmt.Errorf("copy the setup into the VM: %w", err)
	}
	return winRun(ctx, s.cl, `powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -InputFormat None -File C:\takt\project-setup.ps1`, nil, out)
}

func (s *sshSetupVM) Finish(ctx context.Context) error {
	_, _ = winRunOutput(ctx, s.cl, `del /q C:\takt\project-setup.ps1 & shutdown /s /t 3`, nil)
	s.cl.Close()
	return waitDomainGone(ctx, s.vm.name, 10*time.Minute)
}

func (s *sshSetupVM) Close() {
	s.cl.Close()
	s.vm.stop()
}

// The coordinator's part, which tests replace: whether the image is in its
// registry (pull) and whether to share it after building (Share), then
// fetching it, and sharing it in the background.
var (
	askProjectImage = func(key, project string) (WinLeaseReply, error) {
		r, err := askProjectLease("project", key, project, 0)
		if errors.Is(err, ErrNoLease) {
			return WinLeaseReply{Action: "build"}, nil // an older coordinator: build here
		}
		return r, err
	}
	pullProjectImage  = pullWinProjectImage
	shareProjectImage = func(root, key string) error { return spawnWindowsImageJob(root, "share-project", key) }
)

// projectFreeGB is freeGB; tests replace it.
var projectFreeGB = freeGB

func winProjectsDir(root string) string { return filepath.Join(root, "projects") }

// readWinProjectImage is the project image in pdir built on base, or nil.
func readWinProjectImage(pdir string, base winImage) *winProjectImage {
	var p winProjectImage
	raw, err := os.ReadFile(filepath.Join(pdir, "project.json"))
	if err != nil || json.Unmarshal(raw, &p) != nil || p.Base != winBaseVersion(base) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(pdir, "disk.qcow2")); err != nil {
		return nil
	}
	return &p
}

func readWinSetupFailure(pdir string) *winSetupFailure {
	var f winSetupFailure
	raw, err := os.ReadFile(filepath.Join(pdir, "failed.json"))
	if err != nil || json.Unmarshal(raw, &f) != nil {
		return nil
	}
	return &f
}

func writeJSONFile(path string, v any) error {
	raw, _ := json.MarshalIndent(v, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// lockWinProject takes pdir/build.lock, waiting for another job's build of
// the same image (and saying so once).
func lockWinProject(ctx context.Context, pdir string, waiting func()) (func(), error) {
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(pdir, "build.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	said := false
	for {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { f.Close() }, nil
		}
		if !said && waiting != nil {
			waiting()
			said = true
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// winProjectLocked says whether a build holds pdir's lock.
func winProjectLocked(pdir string) bool {
	f, err := os.OpenFile(filepath.Join(pdir, "build.lock"), os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// ensureWinProjectImage is the image spec's jobs boot from on this host,
// built (or pulled) on first use: base with the project's disk. It returns
// how long getting it took when it had to (0 when it was here), and a
// *WinSetupError when the project's setup failed, now or before.
func ensureWinProjectImage(ctx context.Context, root string, base winImage, spec winProjectSpec, log io.Writer) (winImage, float64, error) {
	key := winProjectKey(spec.Setup, spec.Env, base)
	pdir := filepath.Join(winProjectsDir(root), key)
	label := fmt.Sprintf("building %s's Windows image for %s", spec.Host, spec.Project)
	use := func(p *winProjectImage) winImage {
		markUsed(filepath.Join(pdir, "last-used"))
		img := base
		img.Disk = filepath.Join(pdir, "disk.qcow2")
		return img
	}
	failedBefore := func(f *winSetupFailure) error {
		fmt.Fprintf(log, "takt: the Windows setup for %s failed on %s at step %d of %d (exit %d): %s\n", spec.Project, spec.Host, f.Step, f.Steps, f.Code, f.What)
		fmt.Fprintf(log, "takt: it runs again once takt.yml's windows changes, the Windows image does, a day after it failed (%s), or with takt run --no-cache. Its log:\n%s\n", f.At.Local().Format("2 Jan 15:04"), f.Log)
		return &WinSetupError{Project: spec.Project, Step: f.Step, Steps: f.Steps, Code: f.Code, What: f.What, Cached: true}
	}
	if p := readWinProjectImage(pdir, base); p != nil {
		fmt.Fprintf(log, "takt: using %s's Windows image for %s (set up %s)\n", spec.Host, spec.Project, p.BuiltAt.Local().Format("2 Jan 15:04"))
		return use(p), 0, nil
	}
	if f := rememberedFailure(pdir, spec.Fresh, time.Now()); f != nil {
		return winImage{}, 0, failedBefore(f)
	}
	start := time.Now()
	unlock, err := lockWinProject(ctx, pdir, func() {
		fmt.Fprintf(log, "takt: waiting for another job building %s's Windows image for %s\n", spec.Host, spec.Project)
	})
	if err != nil {
		return winImage{}, 0, err
	}
	defer unlock()
	if p := readWinProjectImage(pdir, base); p != nil {
		return use(p), time.Since(start).Seconds(), nil
	}
	if f := rememberedFailure(pdir, spec.Fresh, time.Now()); f != nil {
		return winImage{}, time.Since(start).Seconds(), failedBefore(f)
	}
	steps := splitSetupSteps(spec.Setup)
	reply, err := askProjectImage(key, spec.Project)
	if err != nil {
		fmt.Fprintf(log, "takt: can't ask the coordinator about %s's Windows image (%v); building it here\n", spec.Project, firstLine(err.Error()))
		reply = WinLeaseReply{Action: "build"}
	}
	if reply.Action == "pull" {
		fmt.Fprintf(log, "takt: downloading the Windows image for %s from the coordinator\n", spec.Project)
		if err := pullProjectImage(ctx, reply, base, pdir, key, spec.Project); err == nil {
			p := winProjectImage{Key: key, Project: spec.Project, Base: winBaseVersion(base), BuiltAt: time.Now(), SetupSec: time.Since(start).Seconds(), Steps: len(steps), Pulled: true}
			if err := writeJSONFile(filepath.Join(pdir, "project.json"), p); err != nil {
				return winImage{}, 0, err
			}
			fmt.Fprintf(log, "takt: downloaded it in %s\n", time.Since(start).Round(time.Second))
			return use(&p), time.Since(start).Seconds(), nil
		} else {
			fmt.Fprintf(log, "takt: couldn't download it (%s); building it here\n", firstLine(err.Error()))
		}
	}
	if free := projectFreeGB(root); free >= 0 && free < winProjectMinFreeGB {
		return winImage{}, 0, fmt.Errorf("%s needs %d GB free in %s to build the Windows image for %s, has %d GB", spec.Host, winProjectMinFreeGB, root, spec.Project, free)
	}
	// The setup VM is the job's VM while it builds: it runs within what the
	// job reserved on this host (ask more for installers that need it).
	cores, mem := max(spec.Cores, 2), max(spec.MemMB, 4096)
	fmt.Fprintf(log, "takt: %s: a VM from the image built %s (%d cores, %s) runs the project's setup, %d step(s); its jobs start from the result\n",
		label, base.BuiltAt.Local().Format("2 Jan"), cores, formatMemCap(mem), len(steps))
	building := filepath.Join(pdir, "disk-building.qcow2")
	_ = os.Remove(building)
	name := winSetupPrefix + key // `takt worker windows-run`, which has no job
	if spec.JobID != "" {
		name = winSetupDomain(spec.JobID, spec.Attempt)
	}
	vm, err := bootSetupVM(ctx, base, name, filepath.Join(pdir, "vm"), building, cores, mem)
	if err != nil {
		_ = os.Remove(building)
		return winImage{}, 0, fmt.Errorf("the setup VM: %w", err)
	}
	defer vm.Close()
	prog := newSetupProgress(log, label, steps, 5*time.Minute)
	code, err := vm.Run(ctx, winSetupScript(steps, spec.Env), prog)
	step, tail := prog.done()
	if err != nil {
		_ = os.Remove(building)
		return winImage{}, 0, fmt.Errorf("the setup VM: %w", err)
	}
	if code != 0 {
		_ = os.Remove(building)
		f := winSetupFailure{Key: key, Project: spec.Project, Base: winBaseVersion(base), At: time.Now(), Step: step, Steps: len(steps), Code: code, What: prog.what(step), Log: tail}
		_ = writeJSONFile(filepath.Join(pdir, "failed.json"), f)
		fmt.Fprintf(log, "takt: the Windows setup for %s failed at step %d of %d (exit %d): %s\n", spec.Project, step, len(steps), code, f.What)
		fmt.Fprintf(log, "takt: it runs again once takt.yml's windows changes, the Windows image does, after a day, or with takt run --no-cache\n")
		return winImage{}, 0, &WinSetupError{Project: spec.Project, Step: step, Steps: len(steps), Code: code, What: f.What}
	}
	fmt.Fprintf(log, "takt: %s: the setup passed; shutting the VM down\n", label)
	if err := vm.Finish(ctx); err != nil {
		_ = os.Remove(building)
		return winImage{}, 0, fmt.Errorf("the setup VM didn't shut down: %w", err)
	}
	if err := os.Rename(building, filepath.Join(pdir, "disk.qcow2")); err != nil {
		return winImage{}, 0, err
	}
	p := winProjectImage{Key: key, Project: spec.Project, Base: winBaseVersion(base), BuiltAt: time.Now(), SetupSec: time.Since(start).Seconds(), Steps: len(steps)}
	if err := writeJSONFile(filepath.Join(pdir, "project.json"), p); err != nil {
		return winImage{}, 0, err
	}
	fmt.Fprintf(log, "takt: built %s's Windows image for %s in %s\n", spec.Host, spec.Project, time.Since(start).Round(time.Second))
	if reply.Share {
		if err := shareProjectImage(root, key); err != nil {
			fmt.Fprintf(log, "takt: not sharing it with the other hosts: %v\n", err)
		} else {
			fmt.Fprintf(log, "takt: sharing it with the other hosts in the background\n")
		}
	}
	return use(&p), time.Since(start).Seconds(), nil
}

// pullWinProjectImage downloads a project image from the coordinator's
// registry into pdir/disk.qcow2: an overlay, rebased onto this host's copy
// of the same base image.
func pullWinProjectImage(ctx context.Context, reply WinLeaseReply, base winImage, pdir, key, project string) error {
	acc := winImageRegistry(reply)
	if acc == nil {
		return errors.New("no way to reach the coordinator's registry")
	}
	addr, closeProxy, err := openRegistry(ctx, *acc)
	if err != nil {
		return err
	}
	defer closeProxy()
	tmp := filepath.Join(pdir, "pull")
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	repo := WinProjectRepo(key)
	cfg, err := pullWinArtifact(ctx, "http://"+addr, repo, reply.Tag, tmp, nil)
	if err != nil {
		return err
	}
	if cfg.Project == nil || cfg.Project.Key != key || cfg.Project.Base != winBaseVersion(base) {
		return fmt.Errorf("%s:%s is for another image", repo, reply.Tag)
	}
	shared := filepath.Join(tmp, "disk-shared.qcow2")
	if out, err := exec.CommandContext(ctx, "qemu-img", "rebase", "-u", "-F", "qcow2", "-b", base.disk(), shared).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img rebase: %v: %s", err, strings.TrimSpace(string(out)))
	}
	dst := filepath.Join(pdir, "disk.qcow2")
	if out, err := exec.CommandContext(ctx, "qemu-img", "convert", "-O", "qcow2", "-B", base.disk(), "-F", "qcow2", shared, dst+".tmp").CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img convert: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return os.Rename(dst+".tmp", dst)
}

// shareWinProjectImage pushes the project image key to the coordinator's
// registry: its disk compressed, still an overlay of the base image, which
// every host that pulls it has.
func shareWinProjectImage(ctx context.Context, root, key string, log io.Writer) error {
	base := currentWindowsImage(root)
	if base == nil {
		return errors.New("no Windows image here")
	}
	pdir := filepath.Join(winProjectsDir(root), key)
	// The lock keeps the disk policy off the image while it is read.
	unlock, err := lockWinProject(ctx, pdir, nil)
	if err != nil {
		return err
	}
	defer unlock()
	p := readWinProjectImage(pdir, *base)
	if p == nil {
		return fmt.Errorf("no project image %s on this image", key)
	}
	disk := filepath.Join(pdir, "disk.qcow2")
	reply, err := askProjectLease("project-share", key, p.Project, allocatedBytes(disk))
	if err != nil {
		return err
	}
	if !reply.Share {
		fmt.Fprintf(log, "takt: the coordinator can't hold the Windows image for %s (%s); the other hosts build their own\n", p.Project, reply.Why)
		return nil
	}
	acc := winImageRegistry(reply)
	if acc == nil {
		return errors.New("no way to reach the coordinator's registry")
	}
	shareDir := filepath.Join(pdir, "share")
	_ = os.RemoveAll(shareDir)
	if err := os.MkdirAll(shareDir, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(shareDir)
	t0 := time.Now()
	out := filepath.Join(shareDir, "disk.qcow2")
	if o, err := exec.CommandContext(ctx, "qemu-img", "convert", "-c", "-m", "8", "-W", "-O", "qcow2", "-o", "compression_type=zstd",
		"-B", base.disk(), "-F", "qcow2", disk, out).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img convert: %v: %s", err, strings.TrimSpace(string(o)))
	}
	addr, closeProxy, err := openRegistry(ctx, *acc)
	if err != nil {
		return err
	}
	defer closeProxy()
	repo := WinProjectRepo(key)
	tag := WinProjectTag(key, runtime.GOARCH)
	if err := pushWinArtifact(ctx, "http://"+addr, repo, tag, winImageConfig{Image: *base, Project: p},
		[]string{"disk.qcow2"}, map[string]string{"disk.qcow2": out}, shareDir, nil); err != nil {
		return err
	}
	fmt.Fprintf(log, "takt: shared the Windows image for %s (%s) as %s:%s in %s\n", p.Project, humanBytes(fileSize(out)), repo, tag, time.Since(t0).Round(time.Second))
	return nil
}

func askProjectLease(op, key, project string, size int64) (WinLeaseReply, error) {
	if WindowsImageLease == nil {
		return WinLeaseReply{}, ErrNoLease
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return WindowsImageLease(ctx, WinLeaseRequest{Op: op, Arch: runtime.GOARCH, Format: winImageFormat, Key: key, Project: project, Size: size})
}
