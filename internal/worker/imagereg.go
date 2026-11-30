//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/registry"
)

// Build once, push: the first machine that needs a project's image builds
// it and pushes it to the coordinator's registry under "<hash>-<arch>";
// other machines of that architecture pull it instead of building it. The
// worker reaches the registry through a proxy on 127.0.0.1 it opens over
// the coordinator's pinned TLS, so Docker needs no registry configuration.
// When the registry can't be reached, or a pull fails, the worker builds
// the image itself as before.

// PushTimeout bounds a background push of a freshly built image; it goes on
// when the job that built the image ends, is cancelled or times out.
var PushTimeout = 30 * time.Minute

// registryFor says how this job reaches the coordinator's registry: what
// the job brought (the coordinator's own machine, the Mac's Linux VM), else
// the link this worker joined with. nil means build here only.
func registryFor(req ExecRequest) *registry.Access {
	if os.Getenv("TAKT_REGISTRY") == "off" {
		return nil
	}
	if req.Registry != nil {
		return req.Registry
	}
	cfg, err := loadLinkConfig()
	if err != nil || cfg.Token == "" || cfg.Pin == "" {
		return nil
	}
	return &registry.Access{URLs: cfg.Addresses(), Pin: cfg.Pin, Token: cfg.Token}
}

// openRegistry opens the loopback proxy and returns its host:port; tests
// replace it.
var openRegistry = func(ctx context.Context, acc registry.Access) (string, func(), error) {
	p, err := registry.OpenProxy(ctx, acc)
	if err != nil {
		return "", nil, err
	}
	return p.Addr, p.Close, nil
}

// imageDocker is what getting a built image needs from Docker; tests fake it.
type imageDocker interface {
	Has(ctx context.Context, ref string) bool
	Platform(ctx context.Context) string // the daemon's, e.g. linux/arm64
	ImagePlatform(ctx context.Context, ref string) string
	Pull(ctx context.Context, ref, platform string) error
	Tag(ctx context.Context, src, dst string) error
	Untag(ctx context.Context, ref string)
	Push(ctx context.Context, ref string) error
}

type dockerImages struct{}

func (dockerImages) Has(ctx context.Context, ref string) bool {
	_, err := docker(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	return err == nil
}
func (dockerImages) Platform(ctx context.Context) string {
	out, _ := docker(ctx, "info", "--format", "{{.OSType}}/{{.Architecture}}")
	return normalizePlatform(out)
}
func (dockerImages) ImagePlatform(ctx context.Context, ref string) string {
	out, _ := docker(ctx, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", ref)
	return normalizePlatform(out)
}
func (dockerImages) Pull(ctx context.Context, ref, platform string) error {
	_, err := docker(ctx, "pull", "--quiet", "--platform", platform, ref)
	return err
}
func (dockerImages) Tag(ctx context.Context, src, dst string) error {
	_, err := docker(ctx, "tag", src, dst)
	return err
}
func (dockerImages) Untag(ctx context.Context, ref string) {
	_, _ = docker(ctx, "image", "rm", ref) // only the name: the image keeps its other tag
}
func (dockerImages) Push(ctx context.Context, ref string) error {
	_, err := docker(ctx, "push", "--quiet", ref)
	return err
}

// registryArch is the architecture a daemon's images are tagged with in the
// registry, or "" when it isn't one the registry keeps.
func registryArch(platform string) string {
	os, arch, ok := strings.Cut(platform, "/")
	if !ok || os != "linux" || !slices.Contains(registry.Archs, arch) {
		return ""
	}
	return arch
}

// builtImage makes sure the image tag (takt/<project>:<hash>) is on this
// machine: it is here already, or it is pulled from the registry, or build
// makes it here and a push for the others starts in the background. The job
// never waits for that push.
func builtImage(ctx context.Context, d imageDocker, acc *registry.Access, tag, repo string, build func() error, out io.Writer) error {
	if d.Has(ctx, tag) {
		return nil
	}
	platform := d.Platform(ctx)
	arch := registryArch(platform)
	_, hash, _ := strings.Cut(tag, ":")
	remote := repo + ":" + hash + "-" + arch
	reachable := false
	if acc != nil && arch != "" && hash != "" {
		addr, closeProxy, err := openRegistry(ctx, *acc)
		if err != nil {
			fmt.Fprintf(out, "takt: the coordinator's registry isn't reachable (%v); building %s here\n", err, tag)
		} else {
			reachable = true
			err := pullBuilt(ctx, d, addr+"/"+remote, tag, platform)
			closeProxy()
			if err == nil {
				fmt.Fprintf(out, "takt: pulled %s (%s) from the coordinator's registry\n", tag, arch)
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintf(out, "takt: %s isn't in the coordinator's registry for %s yet; building it here\n", tag, arch)
			if !strings.Contains(err.Error(), "manifest unknown") && !strings.Contains(err.Error(), "not found") {
				fmt.Fprintf(out, "takt: (pull: %s)\n", lastLines(err.Error(), 2))
			}
		}
	}
	if err := build(); err != nil {
		return err
	}
	if !reachable {
		return nil
	}
	if err := startPush(pushRequest{Tag: tag, Remote: remote, Access: *acc}); err != nil {
		fmt.Fprintf(out, "takt: couldn't start pushing %s (%v); other machines build it themselves\n", tag, err)
		return nil
	}
	fmt.Fprintf(out, "takt: pushing %s (%s) to the coordinator's registry in the background; the worker's log says how it went\n", tag, arch)
	return nil
}

// pullBuilt pulls remote, checks it is for this daemon's platform, and names
// it tag; the registry's name is dropped again.
func pullBuilt(ctx context.Context, d imageDocker, remote, tag, platform string) error {
	if err := d.Pull(ctx, remote, platform); err != nil {
		return err
	}
	defer d.Untag(context.Background(), remote)
	if got := d.ImagePlatform(ctx, remote); got != platform {
		return fmt.Errorf("the registry's image is for %s, this machine runs %s", got, platform)
	}
	return d.Tag(ctx, remote, tag)
}

// pushRequest is what `takt worker push-image` pushes: the local tag, its
// name in the registry (repo:hash-arch, no host) and how to reach it.
type pushRequest struct {
	Tag    string          `json:"tag"`
	Remote string          `json:"remote"`
	Access registry.Access `json:"access"`
}

// startPush starts `takt worker push-image` in a unit (or session) of its
// own, so it outlives the job's runner and a restart of the worker service;
// tests replace it. If something kills it anyway, the next machine that
// needs the image builds and pushes it.
var startPush = func(p pushRequest) error {
	dir := filepath.Join(gitship.WorkerCacheDir(), "pushes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "push-*.json") // 0600: it holds the token
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(p)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	exe, err := workerExecutable()
	if err != nil {
		return err
	}
	if err := spawnPush(exe, f.Name(), dir); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return nil
}

// runPushImage is `takt worker push-image <request file>`: it pushes one
// freshly built image and logs the outcome to stderr (the worker's log).
func runPushImage(path string) int {
	raw, err := os.ReadFile(path)
	_ = os.Remove(path)
	var p pushRequest
	if err != nil || json.Unmarshal(raw, &p) != nil {
		fmt.Fprintf(os.Stderr, "takt worker push-image: unreadable request %s\n", path)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), PushTimeout)
	defer cancel()
	start := time.Now()
	if err := pushBuilt(ctx, dockerImages{}, p); err != nil {
		fmt.Fprintf(os.Stderr, "takt: couldn't push %s to the coordinator's registry (%s); other machines build it themselves\n", p.Tag, lastLines(err.Error(), 2))
		return 1
	}
	fmt.Fprintf(os.Stderr, "takt: pushed %s as %s to the coordinator's registry in %s\n", p.Tag, p.Remote, time.Since(start).Round(time.Second))
	return 0
}

// pushBuilt pushes p.Tag as p.Remote through a proxy of its own.
func pushBuilt(ctx context.Context, d imageDocker, p pushRequest) error {
	addr, closeProxy, err := openRegistry(ctx, p.Access)
	if err != nil {
		return err
	}
	defer closeProxy()
	ref := addr + "/" + p.Remote
	if err := d.Tag(ctx, p.Tag, ref); err != nil {
		return err
	}
	defer d.Untag(context.Background(), ref)
	return d.Push(ctx, ref)
}
