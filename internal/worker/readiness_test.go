//go:build !windows

package worker

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// Ubuntu's docker.io has no buildx: the machine showed as online and every
// image build failed with "BuildKit is enabled but the buildx component is
// missing". It needs setup instead, with the package that fixes it.
func TestDockerWithoutBuildxNeedsSetup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux workers run Docker themselves")
	}
	dir := t.TempDir()
	fake := "#!/bin/sh\n[ \"$1\" = buildx ] && [ -f " + filepath.Join(dir, "buildx") + " ] && exit 0\n[ \"$1\" = buildx ] && exit 1\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	reset := func() { buildxMu.Lock(); buildxAt = time.Time{}; buildxMu.Unlock() }
	m := model.Machine{Docker: &model.DockerEngine{}}

	reset()
	items := readiness(m)
	if len(items) != 1 || !items[0].Blocking || !strings.Contains(items[0].Fix, "docker-buildx") {
		t.Fatalf("without buildx: %+v", items)
	}
	_ = os.WriteFile(filepath.Join(dir, "buildx"), nil, 0o644)
	reset()
	if items := readiness(m); len(items) != 0 {
		t.Fatalf("with buildx: %+v", items)
	}
}

// A worker's static probe said "no Docker" for minutes after Docker was
// installed: the machine showed as online while every container job went
// elsewhere. It is getting ready instead, and the next probe reads again.
func TestDockerInstalledSinceTheCachedProbeIsPickedUp(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux workers run Docker themselves")
	}
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	fake := "#!/bin/sh\ncase \"$1\" in info) echo 'linux/x86_64 3 3576000000 {}';; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dockerReadyMu.Lock()
	dockerReadyAt = time.Time{}
	dockerReadyMu.Unlock()

	static.Lock()
	static.probe, static.at, static.refreshing = staticProbe{}, time.Now(), false
	static.Unlock()
	items := readiness(model.Machine{}) // the last static probe found no Docker
	if len(items) != 1 || !items[0].Blocking || items[0].Fix != "" || !strings.Contains(items[0].Detail, "picking it up") {
		t.Fatalf("Docker usable, probe stale: %+v", items)
	}
	static.Lock()
	stale := time.Since(static.at) > StaticProbeTTL
	static.Unlock()
	if !stale {
		t.Fatal("the static probe wasn't marked to be read again")
	}
}

// Docker installed as takt doctor said, then "check again" (takt doctor
// does it): the worker forgets its cached "not installed" and reads
// Docker now, instead of up to a minute later, or never.
func TestCheckAgainReadsDockerAfresh(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux workers run Docker themselves")
	}
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TAKT_CACHE_DIR", "")
	t.Setenv("PATH", dir)
	dockerReadyMu.Lock()
	dockerReadyAt = time.Time{}
	dockerReadyMu.Unlock()
	if item, ok := dockerReadiness(); !ok || item.Detail != "not installed" {
		t.Fatalf("no docker: %+v %v", item, ok)
	}
	static.Lock()
	static.probe, static.at, static.refreshing = staticProbe{}, time.Now(), false
	static.Unlock()

	fake := "#!/bin/sh\ncase \"$1\" in info) echo 'linux/x86_64 3 3576000000 {}';; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	if item, ok := dockerReadiness(); !ok || item.Detail != "not installed" {
		t.Fatalf("the cached reading should stand until checked again: %+v %v", item, ok)
	}
	recheckSetup()
	if _, ok := dockerReadiness(); ok {
		t.Fatal("Docker still not ready after checking again")
	}
	if p := loadStaticProbe(); p.Docker == nil {
		t.Fatal("the static probe still has no Docker after checking again")
	}
}

func TestTartPullProgressIsReadFromItsOutput(t *testing.T) {
	out := "pulling ghcr.io/cirruslabs/macos-tahoe-base:latest...\npulling manifest...\npulling disk (27.1 GB compressed)...\n0%\r1%\r2%\r45%"
	p, ok := ParsePullProgress(out)
	if !ok || p.Percent != 45 || p.Size != "27.1 GB" || p.String() != "downloading 45% of 27.1 GB" {
		t.Fatalf("got %+v %v %q", p, ok, p.String())
	}
	if _, ok := ParsePullProgress("pulling manifest...\nwaiting for lock..."); ok {
		t.Fatal("progress read from output without any")
	}
	if p, _ := ParsePullProgress("pulling NVRAM...\n100%"); p.Percent != 100 || p.String() != "downloading 100%" {
		t.Fatalf("got %+v", p)
	}
}

func TestARunningPullIsFoundWhoeverStartedIt(t *testing.T) {
	ps := "ARGS\n/Users/dev/.local/bin/tart pull ghcr.io/cirruslabs/macos-tahoe-xcode:latest\nsh -c tart pull ghcr.io/cirruslabs/ubuntu:latest && tart pull x\n"
	if !pullInPS(ps, "ghcr.io/cirruslabs/macos-tahoe-xcode:latest") || !pullInPS(ps, "ghcr.io/cirruslabs/ubuntu:latest") {
		t.Fatal("missed a running pull")
	}
	if pullInPS(ps, "ghcr.io/cirruslabs/macos-tahoe-base:latest") {
		t.Fatal("saw a pull that isn't running")
	}
}

func TestDockerProblemsComeWithTheirFix(t *testing.T) {
	cases := []struct {
		out     string
		inGroup bool
		detail  string
		fix     string
	}{
		{"permission denied while trying to connect to the docker API at unix:///var/run/docker.sock", false, "can't use Docker", "usermod -aG docker dev"},
		// Takt's service lingers: logging out never restarts it, so the fix restarts it.
		{"permission denied while trying to connect to the docker API", true, "service started before", "systemctl restart user@$(id -u)"},
		{"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", false, "not running", "systemctl enable --now docker"},
	}
	for _, c := range cases {
		item, ok := DockerProblem(c.out, c.inGroup, "dev", false)
		if !ok || !item.Blocking || !strings.Contains(item.Detail, c.detail) || !strings.Contains(item.Fix, c.fix) {
			t.Errorf("%q: %+v", c.out, item)
		}
	}
}

func TestAGPUDockerCantUseIsANoteNotABlock(t *testing.T) {
	m := model.Machine{GPUs: []model.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 3090"}}, Docker: &model.DockerEngine{GPU: false}}
	item, ok := gpuRuntimeReadiness(m)
	if !ok || item.Blocking || !strings.Contains(item.Fix, "nvidia-ctk") {
		t.Fatalf("got %+v, %v", item, ok)
	}
	// Fix is copied and pasted as a command: nothing but shell in it.
	if want := "sudo nvidia-ctk runtime configure --runtime=docker && sudo systemctl restart docker"; item.Fix != want {
		t.Fatalf("Fix %q, want the bare command %q", item.Fix, want)
	}
	if !strings.Contains(item.Detail, "Restarting Docker stops the container jobs running here") {
		t.Fatalf("Detail should carry the warning: %q", item.Detail)
	}
	m.Docker.GPU = true
	if _, ok := gpuRuntimeReadiness(m); ok {
		t.Fatal("a GPU Docker can use needs no note")
	}
	// An AMD card needs nothing from Docker: its render node is a device.
	amd := model.Machine{GPUs: []model.GPU{{Vendor: "amd", Model: "AMD Radeon RX 570"}}, Docker: &model.DockerEngine{}}
	if item, ok := gpuRuntimeReadiness(amd); ok {
		t.Fatalf("an AMD card got the NVIDIA runtime note: %+v", item)
	}
}

// A machine without git looked ready and lost every job sent to it. It
// needs setup instead, with its system's install command, which takes
// effect without a restart.
func TestAMachineWithoutGitNeedsSetup(t *testing.T) {
	reset := func() { gitReadyMu.Lock(); gitReadyAt = time.Time{}; gitReadyMu.Unlock() }
	defer reset()
	t.Setenv("PATH", t.TempDir())
	reset()
	item, ok := gitReadiness()
	if !ok || !item.Blocking || item.What != model.GitReadyWhat || item.Fix == "" {
		t.Fatalf("without git: %+v %v", item, ok)
	}
	m := model.Machine{Online: true, Readiness: []model.ReadyItem{item}}
	if !m.NoGit() || m.MachineState() != model.StateNeedsSetup {
		t.Fatalf("no git, state %q", m.MachineState())
	}
	if f := GitMissing("linux", "ID=fedora\n").Fix; f != "sudo dnf install git" {
		t.Fatalf("Fedora fix %q", f)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	reset()
	if item, ok := gitReadiness(); ok && runtime.GOOS != "darwin" {
		t.Fatalf("with git: %+v", item)
	}
}
