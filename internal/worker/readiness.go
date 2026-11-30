//go:build !windows

package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

// A machine reports what it still needs before it takes some or all jobs,
// so the dashboard shows a Mac downloading its VM images, or a Linux machine
// whose Docker isn't usable, as getting ready or needing setup instead of a
// green machine that quietly takes nothing.

// macImages are the Tart images a Mac keeps, in the order it downloads
// them: the Linux VM and the macOS base image first (most jobs need one of
// them), the 71 GB Xcode image last (only Xcode and simulator jobs wait).
// What its settings turn off (the Linux VM, macOS VMs) it doesn't get.
func macImages() []macImage {
	var imgs []macImage
	if linuxVMOn() {
		imgs = append(imgs, macImage{LinuxVMImage, "Linux VM image", true})
	}
	if macOSVMsOn() {
		imgs = append(imgs, macImage{MacOSBaseImage, "macOS image", true}, macImage{MacOSXcodeImage, "macOS Xcode image", false})
	}
	return imgs
}

type macImage struct {
	ref      string
	what     string
	blocking bool
}

// readiness lists what m still needs. It is cheap enough for every probe:
// Tart's image list and Docker's state are cached for half a minute.
func readiness(m model.Machine) []model.ReadyItem {
	switch runtime.GOOS {
	case "darwin":
		return macReadiness()
	case "linux":
		// Windows VMs get a note of their own: only Windows jobs wait for them.
		return append(linuxReadiness(m), windowsReadiness()...)
	}
	return nil
}

// linuxReadiness is what a Linux machine needs before it runs container jobs.
func linuxReadiness(m model.Machine) []model.ReadyItem {
	if m.Docker == nil {
		if item, ok := dockerReadiness(); ok {
			return []model.ReadyItem{item}
		}
		// Docker works now, but the cached probe that offers this
		// machine for container jobs is from before it did (Docker was
		// just installed): it showed as online while every container
		// job went elsewhere. Refresh the cache now.
		// At most once a minute, by the cache's age: the probe may run
		// in a short-lived process.
		if st, err := os.Stat(staticProbeCachePath()); err != nil || time.Since(st.ModTime()) > time.Minute {
			startStaticProbeRefresh()
		}
		return []model.ReadyItem{{What: "Docker", Detail: "found since the last check; picking it up", Blocking: true}}
	} else if !buildxPresent() {
		return []model.ReadyItem{BuildxMissing()}
	}
	var items []model.ReadyItem
	if item, ok := gpuRuntimeReadiness(m); ok {
		items = append(items, item)
	}
	if item, ok := containersInteractiveNote(m.Docker, hasSystemdUser(), containersSliceInstalled(), setupInteractiveFix()); ok {
		items = append(items, item)
	}
	return items
}

// gpuRuntimeReadiness notes a GPU that containers can't use: an NVIDIA card
// moved into a machine whose Docker has no NVIDIA runtime yet. The machine
// takes every other job, so the note doesn't block it.
// AMD and Intel cards need nothing from Docker (their render nodes are
// passed as devices), so only an NVIDIA card gets the note. Fix is a pure
// command, copied as it is; the warning lives in Detail.
func gpuRuntimeReadiness(m model.Machine) (model.ReadyItem, bool) {
	if m.Docker == nil || m.Docker.GPU {
		return model.ReadyItem{}, false
	}
	for _, g := range m.GPUs {
		if g.Vendor != "nvidia" {
			continue
		}
		return model.ReadyItem{
			What: "GPU",
			Detail: g.Model + " is here, but Docker can't pass it to jobs; cuda and nvenc jobs go elsewhere until it can. " +
				"Restarting Docker stops the container jobs running here, so run it when the machine is quiet. " +
				"It needs the NVIDIA Container Toolkit (Arch: sudo pacman -S --needed nvidia-container-toolkit; Fedora, Debian and Ubuntu: from NVIDIA's own repository)",
			Fix: "sudo nvidia-ctk runtime configure --runtime=docker && sudo systemctl restart docker",
		}, true
	}
	return model.ReadyItem{}, false
}

func macReadiness() []model.ReadyItem {
	if len(macImages()) == 0 {
		return nil // its VMs are off: it needs nothing
	}
	if tartBin() == "" {
		return []model.ReadyItem{{What: "Tart", Detail: "not installed", Fix: "run the join line from takt join-command on this Mac again", Blocking: true}}
	}
	pulled := tartImages()
	if pulled == nil {
		return nil // tart list failed; say nothing rather than guess
	}
	var items []model.ReadyItem
	for _, img := range macImages() {
		if pulled[img.ref] {
			continue
		}
		item := model.ReadyItem{What: img.what, Detail: "waiting to download", Blocking: img.blocking}
		if tartPullRunning(img.ref) {
			item.Detail = "downloading"
			if p, ok := readPullProgress(img.ref); ok {
				item.Percent = p.Percent
				item.Detail = p.String()
			}
		}
		items = append(items, item)
	}
	return items
}

var (
	tartListMu   sync.Mutex
	tartListAt   time.Time
	tartListSeen map[string]bool
)

// tartImages is the set of image refs Tart has downloaded, by tag, or nil
// when Tart can't be asked.
func tartImages() map[string]bool {
	tartListMu.Lock()
	defer tartListMu.Unlock()
	if time.Since(tartListAt) < 30*time.Second && tartListSeen != nil {
		return tartListSeen
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := tart(ctx, "list", "--source", "oci", "--quiet")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, l := range strings.Fields(out) {
		seen[l] = true
	}
	tartListSeen, tartListAt = seen, time.Now()
	return seen
}

// tartPullRunning says whether any process is downloading image, whoever
// started it.
func tartPullRunning(image string) bool {
	out, err := exec.Command("ps", "-Ao", "args").Output()
	if err != nil {
		return false
	}
	return pullInPS(string(out), image)
}

func pullInPS(ps, image string) bool {
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			if filepath.Base(f[i]) != "tart" || f[i+1] != "pull" {
				continue
			}
			for _, a := range f[i+2:] {
				if a == image {
					return true
				}
			}
		}
	}
	return false
}

// PullProgress is how far a tart pull got, read from its output.
type PullProgress struct {
	Percent int
	Size    string // e.g. "27.1 GB", the compressed disk
}

func (p PullProgress) String() string {
	if p.Size != "" {
		return fmt.Sprintf("downloading %d%% of %s", p.Percent, p.Size)
	}
	return fmt.Sprintf("downloading %d%%", p.Percent)
}

var (
	pullPercentRe = regexp.MustCompile(`(\d{1,3})%`)
	pullSizeRe    = regexp.MustCompile(`pulling disk \(([0-9.]+ [KMGT]?B) compressed\)`)
)

// ParsePullProgress reads tart pull's output: "pulling disk (27.1 GB
// compressed)..." and then percentages separated by carriage returns.
func ParsePullProgress(out string) (PullProgress, bool) {
	var p PullProgress
	if m := pullSizeRe.FindAllStringSubmatch(out, -1); len(m) > 0 {
		p.Size = m[len(m)-1][1]
	}
	all := pullPercentRe.FindAllStringSubmatch(out, -1)
	if len(all) == 0 {
		return p, false
	}
	n, _ := strconv.Atoi(all[len(all)-1][1])
	if n > 100 {
		return p, false
	}
	p.Percent = n
	return p, true
}

func pullLogPath(image string) string {
	slug := image
	if i := strings.LastIndex(slug, "/"); i >= 0 {
		slug = slug[i+1:]
	}
	slug = strings.NewReplacer(":", "-", "@", "-").Replace(slug)
	return filepath.Join(gitship.WorkerCacheDir(), "images", slug+".log")
}

// readPullProgress reads the progress of a pull this worker started; a
// pull someone else started has no log of ours.
func readPullProgress(image string) (PullProgress, bool) {
	f, err := os.Open(pullLogPath(image))
	if err != nil {
		return PullProgress{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || time.Since(st.ModTime()) > 10*time.Minute {
		return PullProgress{}, false // an old log, not this pull
	}
	// The size line is near the top and the newest percentage at the end.
	head := make([]byte, 4096)
	n, _ := f.ReadAt(head, 0)
	tail := make([]byte, 4096)
	off := st.Size() - int64(len(tail))
	if off < 0 {
		off = 0
	}
	m, _ := f.ReadAt(tail, off)
	return ParsePullProgress(string(head[:n]) + "\n" + string(tail[:m]))
}

// keepMacImages downloads the Mac's images one at a time, in order, and
// keeps checking: a new image tag or a deleted image is downloaded again.
// A pull survives worker restarts (it has its own process group) and is
// never started twice.
func keepMacImages(ctx context.Context) {
	if runtime.GOOS != "darwin" {
		return
	}
	for {
		pullNextMacImage()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func pullNextMacImage() {
	if tartBin() == "" {
		return
	}
	pulled := tartImages()
	if pulled == nil {
		return
	}
	for _, img := range macImages() {
		if pulled[img.ref] {
			continue
		}
		if tartPullRunning(img.ref) {
			return // one at a time; it's on its way
		}
		path := pullLogPath(img.ref)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		log, err := os.Create(path)
		if err != nil {
			return
		}
		cmd := exec.Command(tartBin(), "pull", img.ref)
		cmd.Stdout, cmd.Stderr = log, log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			log.Close()
			return
		}
		fmt.Fprintf(os.Stderr, "takt worker: downloading %s (%s)\n", img.what, img.ref)
		go func() {
			_ = cmd.Wait()
			log.Close()
			tartListMu.Lock()
			tartListAt = time.Time{} // look again now it's done
			tartListMu.Unlock()
		}()
		return
	}
}

var (
	dockerReadyMu   sync.Mutex
	dockerReadyAt   time.Time
	dockerReadyItem model.ReadyItem
	dockerReadyOK   bool
)

// dockerReadiness says what a Linux machine needs before it can run
// container jobs, with the command that fixes it.
func dockerReadiness() (model.ReadyItem, bool) {
	dockerReadyMu.Lock()
	defer dockerReadyMu.Unlock()
	if time.Since(dockerReadyAt) < 30*time.Second {
		return dockerReadyItem, dockerReadyOK
	}
	dockerReadyAt = time.Now()
	dockerReadyItem, dockerReadyOK = classifyDocker()
	return dockerReadyItem, dockerReadyOK
}

func classifyDocker() (model.ReadyItem, bool) {
	if _, err := exec.LookPath("docker"); err != nil {
		return model.ReadyItem{What: "Docker", Detail: "not installed", Blocking: true,
			Fix: "install Docker with Compose and buildx (" + DockerInstall + "), then sudo systemctl enable --now docker && sudo usermod -aG docker $USER, then " + restartUserServices}, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return DockerProblem(string(out), inDockerGroup(), os.Getenv("USER"))
	}
	return model.ReadyItem{}, false
}

var (
	buildxMu sync.Mutex
	buildxAt time.Time
	buildxOK bool
)

// buildxPresent says whether docker buildx works, checked at most every
// half minute. Takt builds every image with BuildKit (DOCKER_BUILDKIT=1),
// which needs buildx: Debian and Ubuntu's docker.io doesn't bring it, and
// without it every image build fails.
func buildxPresent() bool {
	buildxMu.Lock()
	defer buildxMu.Unlock()
	if time.Since(buildxAt) < 30*time.Second {
		return buildxOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	buildxAt = time.Now()
	buildxOK = exec.CommandContext(ctx, "docker", "buildx", "version").Run() == nil
	return buildxOK
}

// DockerInstall installs Docker with Compose and buildx from each
// distribution family's own packages.
const DockerInstall = "Arch: sudo pacman -S --needed docker docker-compose docker-buildx; Fedora: sudo dnf install moby-engine docker-compose docker-buildx; Debian/Ubuntu: sudo apt install docker.io docker-compose-v2 docker-buildx"

// restartUserServices is how the worker or coordinator picks up a group:
// they run as this user's systemd services, which outlive a logout.
const restartUserServices = "reboot, or run sudo systemctl restart user@$(id -u) (restarts this user's services); logging out isn't enough, Takt's service keeps running"

// BuildxMissing is the readiness item for Docker without buildx.
func BuildxMissing() model.ReadyItem {
	return model.ReadyItem{What: "Docker buildx", Detail: "missing; Takt builds images with BuildKit", Blocking: true,
		Fix: "Arch: sudo pacman -S --needed docker-buildx; Fedora: sudo dnf install docker-buildx (docker-buildx-plugin with Docker's own packages); Debian/Ubuntu: sudo apt install docker-buildx"}
}

// DockerProblem turns docker info's error into what's wrong and its fix.
func DockerProblem(out string, inGroup bool, user string) (model.ReadyItem, bool) {
	if user == "" {
		user = "$USER"
	}
	low := strings.ToLower(out)
	switch {
	case strings.Contains(low, "permission denied") && inGroup:
		return model.ReadyItem{What: "Docker", Detail: user + " is in the docker group, but Takt's service started before that", Fix: restartUserServices, Blocking: true}, true
	case strings.Contains(low, "permission denied"):
		return model.ReadyItem{What: "Docker", Detail: user + " can't use Docker", Fix: "sudo usermod -aG docker " + user + ", then " + restartUserServices, Blocking: true}, true
	case strings.Contains(low, "cannot connect"), strings.Contains(low, "is the docker daemon running"), strings.Contains(low, "no such file"):
		return model.ReadyItem{What: "Docker", Detail: "not running", Fix: "sudo systemctl enable --now docker", Blocking: true}, true
	}
	return model.ReadyItem{What: "Docker", Detail: "not usable: " + firstLine(out), Blocking: true, Fix: "check `docker info` on this machine"}, true
}

// inDockerGroup says whether /etc/group lists this user in docker, which
// the running session may not have picked up yet.
func inDockerGroup() bool {
	data, err := os.ReadFile("/etc/group")
	if err != nil {
		return false
	}
	user := os.Getenv("USER")
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 4 && f[0] == "docker" {
			for _, u := range strings.Split(f[3], ",") {
				if u == user {
					return true
				}
			}
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
