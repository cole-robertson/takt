//go:build !windows

package worker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

// A worker on a KVM host builds its Windows image itself, the way
// dockur/windows (MIT) gets Windows: the ISO comes from Microsoft's own
// servers (the Evaluation Center's download links), and Windows installs
// unattended from an answer file (winunattend.go). No image is kept
// anywhere else. The steps, each shown on the dashboard:
//
//  1. downloading: Windows 11 Enterprise Evaluation (about 8 GB), the
//     virtio-win drivers (Fedora's), Git for Windows and Win32-OpenSSH;
//  2. installing: Windows Setup in a VM, from the ISO and an answer disc,
//     until the first logon starts OpenSSH;
//  3. setting up: the rest over SSH (Git, no sleep or updates), then a
//     clean shutdown;
//  4. checking: a clone boots and answers, as a job's VM would.
//
// The image then replaces the current one. The evaluation runs 90 days,
// so the worker builds a new one from 85 days on (winvm.go).

var (
	// winEvalPage is the Evaluation Center page with the ISO's links.
	winEvalPage = "https://www.microsoft.com/en-us/evalcenter/download-windows-11-enterprise"
	// winFallbackISO is the ISO when the page gives no link: the one
	// dockur/windows' catalog lists, with its checksum.
	winFallbackISO = struct{ URL, SHA256 string }{
		"https://software-static.download.prss.microsoft.com/dbazure/888969d5-f34g-4e03-ac9d-1f9786c66749/26200.6584.250915-1905.25h2_ge_release_svc_refresh_CLIENTENTERPRISEEVAL_OEMRET_x64FRE_en-us.iso",
		"a61adeab895ef5a4db436e0a7011c92a2ff17bb0357f58b13bbc4062e535e7b9",
	}
	winVirtioURL = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso"

	winGitRelease     = "https://api.github.com/repos/git-for-windows/git/releases/latest"
	winGitAsset       = regexp.MustCompile(`^Git-[0-9.]+-64-bit\.exe$`)
	winGitFallback    = "https://github.com/git-for-windows/git/releases/download/v2.56.1.windows.2/Git-2.56.1.2-64-bit.exe"
	winOpenSSHRelease = "https://api.github.com/repos/PowerShell/Win32-OpenSSH/releases/latest"
	winOpenSSHAsset   = regexp.MustCompile(`^OpenSSH-Win64-v[0-9.]+\.msi$`)
	winOpenSSHFallbck = "https://github.com/PowerShell/Win32-OpenSSH/releases/download/10.4.0.0p1-Preview/OpenSSH-Win64-v10.4.0.0.msi"

	// A browser's user agent for Microsoft, whose pages answer scripts
	// differently; a plain one elsewhere, as fedorapeople.org puts browsers
	// through a bot check (Anubis) and hands them a web page instead.
	winBrowserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
	winPlainAgent   = "takt"

	winFwlinkRe  = regexp.MustCompile(`(?i)https://go\.microsoft\.com/fwlink(?:/p)?/\?[^"'<>\s]+`)
	winEvalISORe = regexp.MustCompile(`(?i)CLIENTENTERPRISEEVAL.*x64FRE_en-us\.iso$`)
)

// evalLinks are the page's download links for US English, in page order:
// Microsoft lists the x64 Enterprise ISO first, then LTSC and ARM.
func evalLinks(page string) []string {
	page = strings.NewReplacer("&amp;", "&", "&#38;", "&").Replace(page)
	var links []string
	seen := map[string]bool{}
	for _, l := range winFwlinkRe.FindAllString(page, -1) {
		low := strings.ToLower(l)
		if !strings.Contains(low, "culture=en-us") || !strings.Contains(low, "country=us") || seen[low] {
			continue
		}
		seen[low] = true
		links = append(links, l)
	}
	return links
}

// isEvalISO says whether a resolved download is the x64 Enterprise
// Evaluation ISO in US English (not LTSC, IoT or ARM).
func isEvalISO(u string) bool {
	if p, err := url.Parse(u); err == nil {
		u = p.Path
	}
	return winEvalISORe.MatchString(path.Base(u))
}

var winHTTP = &http.Client{
	// fedorapeople.org redirects to plain http: stay on https.
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 10 {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme == "http" && strings.HasSuffix(req.URL.Host, "fedorapeople.org") {
			req.URL.Scheme = "https"
		}
		return nil
	},
}

// userAgentFor picks the user agent a download host answers properly.
func userAgentFor(u string) string {
	if p, err := url.Parse(u); err == nil && (p.Host == "microsoft.com" || strings.HasSuffix(p.Host, ".microsoft.com")) {
		return winBrowserAgent
	}
	return winPlainAgent
}

func winRequest(ctx context.Context, method, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgentFor(u))
	return winHTTP.Do(req)
}

// resolveWindowsISO finds the ISO's URL: the Evaluation Center's link that
// resolves to the x64 Enterprise ISO, else the catalogued one (whose
// checksum is known).
func resolveWindowsISO(ctx context.Context, log io.Writer) (u, sum string) {
	if resp, err := winRequest(ctx, "GET", winEvalPage); err == nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		for _, l := range evalLinks(string(body)) {
			hr, err := winRequest(ctx, "HEAD", l)
			if err != nil {
				continue
			}
			hr.Body.Close()
			if hr.StatusCode < 400 && isEvalISO(hr.Request.URL.String()) {
				return hr.Request.URL.String(), ""
			}
		}
		fmt.Fprintln(log, "takt: the Evaluation Center page gave no x64 Enterprise link; using the catalogued ISO")
	} else {
		fmt.Fprintf(log, "takt: the Evaluation Center page: %v; using the catalogued ISO\n", err)
	}
	return winFallbackISO.URL, winFallbackISO.SHA256
}

// latestAsset is the download URL of the newest release's asset matching
// re, or fallback when GitHub doesn't say.
func latestAsset(ctx context.Context, api string, re *regexp.Regexp, fallback string) string {
	resp, err := winRequest(ctx, "GET", api)
	if err != nil {
		return fallback
	}
	defer resp.Body.Close()
	var rel struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&rel) != nil {
		return fallback
	}
	for _, a := range rel.Assets {
		if re.MatchString(a.Name) && strings.HasPrefix(a.URL, "https://github.com/") {
			return a.URL
		}
	}
	return fallback
}

// download fetches u to dst, resuming dst.part, and reports progress. A
// finished dst is kept and not fetched again.
func download(ctx context.Context, u, dst string, progress func(done, total int64)) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	part := dst + ".part"
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgentFor(u))
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := winHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		have = 0
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		return os.Rename(part, dst) // it was all there
	default:
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return fmt.Errorf("%s: got a web page, not the file (a bot check or an error page)", u)
	}
	total := int64(-1)
	if resp.ContentLength >= 0 {
		total = have + resp.ContentLength
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	done := have
	last := time.Time{}
	buf := make([]byte, 1<<20)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				f.Close()
				return err
			}
			done += int64(n)
			if progress != nil && time.Since(last) > 2*time.Second {
				progress(done, total)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if total >= 0 && done != total {
		return fmt.Errorf("%s: got %d of %d bytes", u, done, total)
	}
	if progress != nil {
		progress(done, total)
	}
	return os.Rename(part, dst)
}

func sha256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func randomPassword() string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 24)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[n.Int64()]
	}
	return string(b)
}

// allocatedBytes is how much of a disk image is written so far.
func allocatedBytes(p string) int64 {
	var st syscall.Stat_t
	if syscall.Stat(p, &st) != nil {
		return 0
	}
	return st.Blocks * 512
}

// winBuilder is one image build: its state goes to dir/build.json for the
// dashboard, its log to log.
type winBuilder struct {
	dir   string
	log   io.Writer
	mu    sync.Mutex
	state winBuildState
}

func (b *winBuilder) set(f func(*winBuildState)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(&b.state)
	writeWinBuildState(b.dir, b.state)
}

func (b *winBuilder) say(format string, a ...any) {
	fmt.Fprintf(b.log, time.Now().Format("15:04:05")+" takt: "+format+"\n", a...)
}

// BuildWindowsImage builds a Windows image in dir and makes it current.
// One build runs at a time (dir/build.lock).
func BuildWindowsImage(ctx context.Context, dir string, log io.Writer) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "build.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errWinBuildRunning
	}
	b := &winBuilder{dir: dir, log: log}
	start := time.Now()
	err = b.build(ctx)
	if err != nil {
		b.say("the build failed after %s: %v", time.Since(start).Round(time.Second), err)
		b.set(func(s *winBuildState) { *s = winBuildState{Error: firstLine(err.Error()), FailedAt: time.Now()} })
		return err
	}
	b.say("the image is ready after %s", time.Since(start).Round(time.Second))
	b.set(func(s *winBuildState) { *s = winBuildState{} })
	return nil
}

func (b *winBuilder) build(ctx context.Context) error {
	if c := checkWindowsHost(); len(c.Missing) > 0 || !c.KVMWritable {
		item, _ := winHostItem(c)
		return fmt.Errorf("%s: %s", item.Detail, item.Fix)
	}
	code, varsTemplate, _ := findOVMF()
	ensureLibvirtSession()
	b.destroyLeftovers()

	// 1. Downloads.
	dl := filepath.Join(b.dir, "downloads")
	if err := os.MkdirAll(dl, 0o755); err != nil {
		return err
	}
	fetch := func(what, u, dst string) error {
		b.say("downloading %s from %s", what, u)
		b.set(func(s *winBuildState) { *s = winBuildState{Phase: "downloading", What: what} })
		return download(ctx, u, dst, func(done, total int64) {
			b.set(func(s *winBuildState) { s.Done, s.Total = done, total })
		})
	}
	b.set(func(s *winBuildState) { *s = winBuildState{Phase: "downloading", What: "Windows"} })
	if st, err := os.Stat(filepath.Join(dl, "virtio-win.iso")); err == nil && st.Size() < 100<<20 {
		_ = os.Remove(filepath.Join(dl, "virtio-win.iso")) // a web page an older build kept
	}
	isoURL, isoSum := resolveWindowsISO(ctx, b.log)
	isoName := path.Base(mustURLPath(isoURL))
	iso := filepath.Join(dl, isoName)
	if err := fetch("Windows", isoURL, iso); err != nil {
		return fmt.Errorf("download Windows: %w", err)
	}
	if isoSum != "" {
		if got, err := sha256File(iso); err != nil || got != isoSum {
			_ = os.Remove(iso)
			return fmt.Errorf("the Windows ISO's checksum is %s, not %s", got, isoSum)
		}
	}
	pruneDownloads(dl, isoName)
	virtio := filepath.Join(dl, "virtio-win.iso")
	if err := fetch("virtio drivers", winVirtioURL, virtio); err != nil {
		return fmt.Errorf("download the virtio drivers: %w", err)
	}
	gitURL := latestAsset(ctx, winGitRelease, winGitAsset, winGitFallback)
	gitExe := filepath.Join(dl, path.Base(gitURL))
	if err := fetch("Git for Windows", gitURL, gitExe); err != nil {
		return fmt.Errorf("download Git for Windows: %w", err)
	}
	sshURL := latestAsset(ctx, winOpenSSHRelease, winOpenSSHAsset, winOpenSSHFallbck)
	sshMSI := filepath.Join(dl, path.Base(sshURL))
	if err := fetch("OpenSSH", sshURL, sshMSI); err != nil {
		return fmt.Errorf("download OpenSSH: %w", err)
	}

	// 2. Install.
	stamp := time.Now().Format("20060102-150405")
	vdir := filepath.Join(b.dir, "images", stamp)
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(vdir)
		}
	}()
	img := winImage{Format: winImageFormat, ISO: isoName, Code: code, Dir: vdir}
	pub, err := newWinKey(img.key())
	if err != nil {
		return err
	}
	password := randomPassword()
	if err := os.WriteFile(filepath.Join(vdir, "password"), []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	answer := filepath.Join(vdir, "answer.iso")
	if err := writeAnswerDisc(answer, password, pub, gitExe, sshMSI); err != nil {
		return fmt.Errorf("answer disc: %w", err)
	}
	defer os.Remove(answer)

	var cl *ssh.Client
	var hostKey ssh.PublicKey
	name := winBuildPrefix + stamp
	cores := min(4, runtime.NumCPU())
	for try := 1; ; try++ {
		cl, hostKey, err = b.install(ctx, img, varsTemplate, name, cores, []string{iso, virtio, answer})
		if err == nil {
			break
		}
		if try == 3 || ctx.Err() != nil || !errors.Is(err, errSetupDidntStart) {
			return err
		}
		b.say("%v; starting over (try %d of 3)", err, try+1)
	}
	defer func() {
		cl.Close()
		dctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, _ = virsh(dctx, "destroy", name)
	}()

	// 3. Set up over SSH, then shut down cleanly.
	b.say("Windows is up; setting it up over SSH")
	b.set(func(s *winBuildState) { *s = winBuildState{Phase: "setting up"} })
	for _, step := range winSetupSteps {
		b.say("%s", step.What)
		code, err := winRun(ctx, cl, step.Command, nil, b.log)
		if err != nil {
			return fmt.Errorf("set up Windows: %s: %w", step.What, err)
		}
		if code != 0 && step.Fatal {
			return fmt.Errorf("set up Windows: %s: exit %d (see %s)", step.What, code, filepath.Join(b.dir, "build.log"))
		}
		if code != 0 {
			b.say("%s didn't work (exit %d); going on without it", step.What, code)
		}
	}
	img.HostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))
	_, _ = winRunOutput(ctx, cl, `rmdir /s /q C:\takt\setup`, nil)
	_, _ = winRunOutput(ctx, cl, `shutdown /s /t 3`, nil)
	cl.Close()
	if err := waitDomainGone(ctx, name, 10*time.Minute); err != nil {
		return fmt.Errorf("Windows didn't shut down: %w", err)
	}
	_ = os.Remove(answer)

	// 4. A clone boots and answers, as a job's would.
	b.say("starting a test VM from the new image")
	b.set(func(s *winBuildState) { *s = winBuildState{Phase: "checking"} })
	img.BuiltAt = time.Now()
	t0 := time.Now()
	vm, err := startWinVM(ctx, img, winCheckPrefix+stamp, filepath.Join(b.dir, "check-"+stamp), 2, 4096, false)
	if err != nil {
		return fmt.Errorf("test VM: %w", err)
	}
	defer vm.stop()
	tc, err := waitWinSSH(ctx, vm.port, img.key(), img.HostKey, 5*time.Minute, nil)
	if err != nil {
		return fmt.Errorf("the test VM didn't answer over SSH: %w", err)
	}
	img.BootSec = time.Since(t0).Seconds()
	out, err := winRunOutput(ctx, tc, "ver && git --version && where bash", nil)
	tc.Close()
	if err != nil {
		return fmt.Errorf("the test VM: %w", err)
	}
	b.say("the test VM answered after %.0fs:\n%s", img.BootSec, strings.TrimSpace(out))
	img.Windows = windowsVersion(out)
	vm.stop()

	// The image is ready: point current at it.
	raw, _ := json.MarshalIndent(img, "", "  ")
	if err := os.WriteFile(filepath.Join(vdir, "image.json"), raw, 0o644); err != nil {
		return err
	}
	tmp := filepath.Join(b.dir, "current.tmp")
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Join("images", stamp), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(b.dir, "current")); err != nil {
		return err
	}
	ok = true
	if os.Getenv("TAKT_PROBE_NO_CACHE") != "1" { // a test build leaves the worker's cache alone
		RefreshStaticProbe() // offer windows now, not at the next refresh
	}
	return nil
}

// winBootKeyPresses is how many seconds of the install disc's boot prompt
// get a key press.
const winBootKeyPresses = 10

var errSetupDidntStart = errors.New("Windows Setup didn't start writing to the disk")

// install runs Windows Setup in a VM until the first logon has OpenSSH up,
// and returns a connection to it.
func (b *winBuilder) install(ctx context.Context, img winImage, varsTemplate, name string, cores int, cdroms []string) (*ssh.Client, ssh.PublicKey, error) {
	b.set(func(s *winBuildState) { *s = winBuildState{Phase: "installing"} })
	_, _ = virsh(context.Background(), "destroy", name)
	_ = os.Remove(img.disk())
	if out, err := exec.CommandContext(ctx, "qemu-img", "create", "-q", "-f", "qcow2", img.disk(), "128G").CombinedOutput(); err != nil {
		return nil, nil, fmt.Errorf("qemu-img: %v: %s", err, out)
	}
	if err := copyVMFile(varsTemplate, img.vars()); err != nil {
		return nil, nil, err
	}
	port, err := freeLocalPort()
	if err != nil {
		return nil, nil, err
	}
	d := winDomain{Name: name, Cores: cores, MemMB: 4096, Disk: img.disk(), Code: img.Code, Vars: img.vars(), CDROMs: cdroms, SSHPort: port}
	xmlPath := filepath.Join(img.Dir, "build-domain.xml")
	if err := os.WriteFile(xmlPath, []byte(d.XML()), 0o600); err != nil {
		return nil, nil, err
	}
	b.say("starting Windows Setup in %s (%d cores, 4 GB)", name, cores)
	if _, err := virsh(ctx, "create", xmlPath); err != nil {
		return nil, nil, err
	}
	if err := adoptVMScope(name, d.MemMB, false); err != nil {
		b.say("the VM stays in libvirt's cgroup: %v", err)
	}
	fail := func(err error) (*ssh.Client, ssh.PublicKey, error) {
		dctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, _ = virsh(dctx, "destroy", name)
		return nil, nil, err
	}
	// The disc's boot loader asks for a key ("Press any key to boot from
	// CD or DVD") and boots the disk instead when none comes, so press
	// one for it while it asks: it does within a few seconds of starting.
	// Not longer: by 20 seconds Setup's window is up, and a space there
	// presses its Cancel button. A missed prompt leaves the disk empty,
	// which install catches and starts over.
	for i := 0; i < winBootKeyPresses && ctx.Err() == nil; i++ {
		_, _ = virsh(ctx, "send-key", name, "KEY_SPACE")
		time.Sleep(time.Second)
	}
	var mu sync.Mutex
	var hostKey ssh.PublicKey
	sshCtx, stopSSH := context.WithCancel(ctx)
	defer stopSSH()
	type conn struct {
		cl  *ssh.Client
		err error
	}
	got := make(chan conn, 1)
	go func() {
		cl, err := waitWinSSH(sshCtx, port, img.key(), "", 2*time.Hour, func(k ssh.PublicKey) {
			mu.Lock()
			hostKey = k
			mu.Unlock()
		})
		got <- conn{cl, err}
	}()
	started := time.Now()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case c := <-got:
			if c.err != nil {
				return fail(fmt.Errorf("Windows didn't answer over SSH: %w", c.err))
			}
			mu.Lock()
			defer mu.Unlock()
			return c.cl, hostKey, nil
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-tick.C:
			written := allocatedBytes(img.disk())
			b.set(func(s *winBuildState) { s.Done = written })
			if time.Since(started) > 5*time.Minute && written < 512<<20 {
				return fail(errSetupDidntStart)
			}
			sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			state, err := virsh(sctx, "domstate", name)
			cancel()
			if err != nil || !strings.Contains(state, "running") {
				return fail(fmt.Errorf("the VM stopped during Windows Setup (%s); its log is in ~/.cache/libvirt/qemu/log/%s.log", strings.TrimSpace(state), name))
			}
		}
	}
}

// waitDomainGone waits for a transient domain to shut off (and so vanish).
func waitDomainGone(ctx context.Context, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := virsh(sctx, "list", "--name")
		cancel()
		if err == nil && !containsField(out, name) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return errors.New("still running after " + timeout.String())
}

func containsField(s, f string) bool {
	for _, x := range strings.Fields(s) {
		if x == f {
			return true
		}
	}
	return false
}

// destroyLeftovers stops a build's or test boot's VM an interrupted build left.
func (b *winBuilder) destroyLeftovers() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := virsh(ctx, "list", "--name")
	if err != nil {
		return
	}
	for _, n := range strings.Fields(out) {
		if strings.HasPrefix(n, winBuildPrefix) || strings.HasPrefix(n, winCheckPrefix) {
			b.say("stopping %s, left by an earlier build", n)
			_, _ = virsh(ctx, "destroy", n)
		}
	}
	entries, _ := os.ReadDir(b.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "check-") {
			_ = os.RemoveAll(filepath.Join(b.dir, e.Name()))
		}
	}
	cur := currentWindowsImage(b.dir)
	imgs, _ := os.ReadDir(filepath.Join(b.dir, "images"))
	for _, e := range imgs {
		p := filepath.Join(b.dir, "images", e.Name())
		if !fileExists(filepath.Join(p, "image.json")) && (cur == nil || p != cur.Dir) {
			_ = os.RemoveAll(p) // a build that never finished
		}
	}
}

// pruneDownloads deletes Windows ISOs other than keep: an older build's.
func pruneDownloads(dl, keep string) {
	entries, _ := os.ReadDir(dl)
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(strings.ToLower(strings.TrimSuffix(n, ".part")), ".iso") && n != keep && n != keep+".part" && !strings.HasPrefix(n, "virtio-win") {
			_ = os.Remove(filepath.Join(dl, n))
		}
	}
}

func mustURLPath(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Path
	}
	return u
}

// writeAnswerDisc writes the disc Windows Setup reads its answers from.
func writeAnswerDisc(dst, password, pubKey, gitExe, sshMSI string) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	err = writeISO(f, "TAKT", []isoFile{
		{Name: "AUTOUNATTEND.XML", Data: []byte(winAnswerFile(password))},
		{Name: "TAKTSETUP.PS1", Data: []byte(winFirstLogonScript)},
		{Name: "TAKT.PUB", Data: []byte(pubKey + "\n")},
		{Name: "GIT.EXE", Path: gitExe},
		{Name: "OPENSSH.MSI", Path: sshMSI},
	}, time.Now())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// runWindowsImageCLI is `takt worker windows-image <build|status>`.
func runWindowsImageCLI(args []string) int {
	dir, _ := windowsImageDir()
	if len(args) == 0 {
		args = []string{"status"}
	}
	switch args[0] {
	case "build":
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker windows-image:", err)
			return 1
		}
		logf, err := os.OpenFile(filepath.Join(dir, "build.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, "takt worker windows-image:", err)
			return 1
		}
		defer logf.Close()
		if err := BuildWindowsImage(context.Background(), dir, io.MultiWriter(logf, os.Stderr)); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker windows-image:", err)
			return 1
		}
		return 0
	case "status":
		fmt.Println("image dir:", dir)
		if item, bad := winHostItem(checkWindowsHost()); bad {
			fmt.Printf("%s: %s (fix: %s)\n", item.What, item.Detail, item.Fix)
		}
		cur := currentWindowsImage(dir)
		if cur != nil {
			fmt.Printf("current: %s, built %s, %s, boots in %.0fs\n", cur.Dir, cur.BuiltAt.Local().Format("2 Jan 2006 15:04"), cur.Windows, cur.BootSec)
		}
		plan := planWindowsImage(time.Now(), cur, readWinBuildState(dir), winBuildRunning(dir))
		if plan.Note != nil {
			fmt.Printf("%s: %s\n", plan.Note.What, plan.Note.Detail)
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: takt worker windows-image <build|status>")
	return 2
}

// windowsVersion is the line ver prints ("Microsoft Windows [Version
// 10.0.26300.9457]") from a command's output.
func windowsVersion(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Microsoft Windows") {
			return l
		}
	}
	return ""
}
