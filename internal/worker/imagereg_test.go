//go:build !windows

package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"takt.now/takt/internal/registry"
)

// fakeImages is a Docker daemon of one platform with a registry behind it.
type fakeImages struct {
	mu       sync.Mutex
	platform string
	local    map[string]string // ref -> platform
	remote   map[string]string // registry ref (no host) -> platform
	pushErr  error
	calls    []string
}

func newFakeImages(platform string) *fakeImages {
	return &fakeImages{platform: platform, local: map[string]string{}, remote: map[string]string{}}
}

func (f *fakeImages) log(s string) {
	f.calls = append(f.calls, s)
}

func stripHost(ref string) string {
	_, rest, _ := strings.Cut(ref, "/")
	return rest
}

func (f *fakeImages) Has(_ context.Context, ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.local[ref]
	return ok
}
func (f *fakeImages) Platform(context.Context) string { return f.platform }
func (f *fakeImages) ImagePlatform(_ context.Context, ref string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.local[ref]
}
func (f *fakeImages) Pull(_ context.Context, ref, platform string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("pull " + stripHost(ref) + " " + platform)
	p, ok := f.remote[stripHost(ref)]
	if !ok {
		return errors.New("docker pull: exit status 1: manifest unknown")
	}
	f.local[ref] = p
	return nil
}
func (f *fakeImages) Tag(_ context.Context, src, dst string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.local[src]
	if !ok {
		return fmt.Errorf("no image %s", src)
	}
	f.local[dst] = p
	return nil
}
func (f *fakeImages) Untag(_ context.Context, ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.local, ref)
}
func (f *fakeImages) Push(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("push " + stripHost(ref))
	if f.pushErr != nil {
		return f.pushErr
	}
	f.remote[stripHost(ref)] = f.local[ref]
	return nil
}

func withRegistry(t *testing.T, err error) *int {
	t.Helper()
	opened := 0
	old := openRegistry
	openRegistry = func(context.Context, registry.Access) (string, func(), error) {
		if err != nil {
			return "", nil, err
		}
		opened++
		return "127.0.0.1:5999", func() {}, nil
	}
	t.Cleanup(func() { openRegistry = old })
	return &opened
}

var acc = &registry.Access{URLs: []string{"https://chalk.local:7743"}, Pin: "sha256//x", Token: "t"}

const tag = "takt/chatwithwork:0123456789abcdef"

func builder(d *fakeImages, builds *int) func() error {
	return func() error {
		*builds++
		d.local[tag] = d.platform
		return nil
	}
}

func TestABuildIsPushedAndAnotherMachinePullsIt(t *testing.T) {
	withRegistry(t, nil)
	chalk := newFakeImages("linux/amd64")
	builds := 0
	var log bytes.Buffer
	wait, err := builtImage(context.Background(), chalk, acc, tag, "takt/chatwithwork", builder(chalk, &builds), &log)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	if builds != 1 || !strings.Contains(log.String(), "pushed "+tag+" (amd64)") {
		t.Fatalf("builds=%d log:\n%s", builds, log.String())
	}
	if _, ok := chalk.local["127.0.0.1:5999/takt/chatwithwork:0123456789abcdef-amd64"]; ok {
		t.Fatal("the registry's name for the image was left behind")
	}

	// flow shares chalk's registry and pulls instead of building.
	flow := newFakeImages("linux/amd64")
	flow.remote = chalk.remote
	builds = 0
	log.Reset()
	wait, err = builtImage(context.Background(), flow, acc, tag, "takt/chatwithwork", builder(flow, &builds), &log)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	if builds != 0 || flow.local[tag] != "linux/amd64" {
		t.Fatalf("flow built (%d) or lacks the image: %v\n%s", builds, flow.local, log.String())
	}
	if len(flow.local) != 1 {
		t.Fatalf("flow kept the registry's name: %v", flow.local)
	}
	if !strings.Contains(log.String(), "pulled "+tag) {
		t.Fatalf("log:\n%s", log.String())
	}
}

func TestAnArm64MachineNeverPullsTheAmd64Build(t *testing.T) {
	withRegistry(t, nil)
	chalk := newFakeImages("linux/amd64")
	builds := 0
	wait, _ := builtImage(context.Background(), chalk, acc, tag, "takt/chatwithwork", builder(chalk, &builds), &bytes.Buffer{})
	wait()

	mac := newFakeImages("linux/arm64") // the Mac's Linux VM
	mac.remote = chalk.remote
	builds = 0
	var log bytes.Buffer
	wait, err := builtImage(context.Background(), mac, acc, tag, "takt/chatwithwork", builder(mac, &builds), &log)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	if builds != 1 || mac.local[tag] != "linux/arm64" {
		t.Fatalf("the Mac should build its own arm64 image: builds=%d %v", builds, mac.local)
	}
	want := []string{"pull takt/chatwithwork:0123456789abcdef-arm64 linux/arm64", "push takt/chatwithwork:0123456789abcdef-arm64"}
	if fmt.Sprint(mac.calls) != fmt.Sprint(want) {
		t.Fatalf("calls %q, want %q", mac.calls, want)
	}
	if len(chalk.remote) != 2 {
		t.Fatalf("the registry should hold one image per arch: %v", chalk.remote)
	}
}

func TestAPulledImageOfTheWrongPlatformIsDropped(t *testing.T) {
	withRegistry(t, nil)
	flow := newFakeImages("linux/amd64")
	// Mislabelled in the registry: an arm64 image under the amd64 tag.
	flow.remote["takt/chatwithwork:0123456789abcdef-amd64"] = "linux/arm64"
	builds := 0
	var log bytes.Buffer
	wait, err := builtImage(context.Background(), flow, acc, tag, "takt/chatwithwork", builder(flow, &builds), &log)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	if builds != 1 || flow.local[tag] != "linux/amd64" {
		t.Fatalf("builds=%d local=%v", builds, flow.local)
	}
	for ref := range flow.local {
		if strings.HasPrefix(ref, "127.0.0.1") {
			t.Fatalf("the wrong-platform pull was kept as %s", ref)
		}
	}
}

func TestAnUnreachableRegistryBuildsLocallyAsBefore(t *testing.T) {
	withRegistry(t, fmt.Errorf("%w: dial tcp: connection refused", registry.ErrUnreachable))
	zenbook := newFakeImages("linux/amd64")
	builds := 0
	var log bytes.Buffer
	wait, err := builtImage(context.Background(), zenbook, acc, tag, "takt/chatwithwork", builder(zenbook, &builds), &log)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	if builds != 1 || len(zenbook.calls) != 0 {
		t.Fatalf("builds=%d calls=%v", builds, zenbook.calls)
	}
	if !strings.Contains(log.String(), "isn't reachable") {
		t.Fatalf("log:\n%s", log.String())
	}
}

func TestAFailedPushKeepsTheLocalBuild(t *testing.T) {
	withRegistry(t, nil)
	flow := newFakeImages("linux/amd64")
	flow.pushErr = errors.New("docker push: exit status 1: DENIED: the registry's disk has under 50 GB free")
	builds := 0
	var log bytes.Buffer
	wait, err := builtImage(context.Background(), flow, acc, tag, "takt/chatwithwork", builder(flow, &builds), &log)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	if flow.local[tag] == "" || !strings.Contains(log.String(), "couldn't push") {
		t.Fatalf("local=%v log:\n%s", flow.local, log.String())
	}
}

func TestNoRegistryAndImagesAlreadyHereSkipIt(t *testing.T) {
	opened := withRegistry(t, nil)
	flow := newFakeImages("linux/amd64")
	builds := 0
	wait, _ := builtImage(context.Background(), flow, nil, tag, "takt/chatwithwork", builder(flow, &builds), &bytes.Buffer{})
	wait()
	if builds != 1 || *opened != 0 {
		t.Fatalf("without access: builds=%d opened=%d", builds, *opened)
	}
	wait, _ = builtImage(context.Background(), flow, acc, tag, "takt/chatwithwork", builder(flow, &builds), &bytes.Buffer{})
	wait()
	if builds != 1 || *opened != 0 {
		t.Fatalf("an image already here was built (%d) or the registry opened (%d)", builds, *opened)
	}
	// A daemon whose platform the registry doesn't keep builds without it.
	odd := newFakeImages("linux/riscv64")
	wait, _ = builtImage(context.Background(), odd, acc, tag, "takt/chatwithwork", builder(odd, &builds), &bytes.Buffer{})
	wait()
	if *opened != 0 {
		t.Fatal("opened the registry for an architecture it doesn't keep")
	}
}

func TestRegistryAccessComesFromTheJobFirst(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if got := registryFor(ExecRequest{}); got != nil {
		t.Fatalf("no link config and nothing in the job: %+v", got)
	}
	if got := registryFor(ExecRequest{Registry: acc}); got != acc {
		t.Fatalf("job access not used: %+v", got)
	}
	t.Setenv("TAKT_REGISTRY", "off")
	if got := registryFor(ExecRequest{Registry: acc}); got != nil {
		t.Fatal("TAKT_REGISTRY=off still used the registry")
	}
}
