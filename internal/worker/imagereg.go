//go:build !windows

package worker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"takt.now/takt/internal/registry"
)

// Build once, push: the first machine that needs a project's image builds
// it and pushes it to the coordinator's registry under "<hash>-<arch>";
// other machines of that architecture pull it instead of building it. The
// worker reaches the registry through a proxy on 127.0.0.1 it opens over
// the coordinator's pinned TLS, so Docker needs no registry configuration.
// When the registry can't be reached, or a pull fails, the worker builds
// the image itself as before.

// PushTimeout bounds a push of a freshly built image.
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
// makes it here and it is pushed for the others. The returned wait blocks
// until that push ends and logs how it went; call it once the job is done.
func builtImage(ctx context.Context, d imageDocker, acc *registry.Access, tag, repo string, build func() error, out io.Writer) (wait func(), err error) {
	noop := func() {}
	if d.Has(ctx, tag) {
		return noop, nil
	}
	platform := d.Platform(ctx)
	arch := registryArch(platform)
	_, hash, _ := strings.Cut(tag, ":")
	addr, closeProxy := "", func() {}
	if acc != nil && arch != "" && hash != "" {
		var err error
		var cl func()
		if addr, cl, err = openRegistry(ctx, *acc); err != nil {
			fmt.Fprintf(out, "takt: the coordinator's registry isn't reachable (%v); building %s here\n", err, tag)
			addr = ""
		} else {
			closeProxy = cl
		}
	}
	remote := addr + "/" + repo + ":" + hash + "-" + arch
	if addr != "" {
		err := pullBuilt(ctx, d, remote, tag, platform)
		if err == nil {
			closeProxy()
			fmt.Fprintf(out, "takt: pulled %s (%s) from the coordinator's registry\n", tag, arch)
			return noop, nil
		}
		if ctx.Err() != nil {
			closeProxy()
			return noop, ctx.Err()
		}
		fmt.Fprintf(out, "takt: %s isn't in the coordinator's registry for %s yet; building it here\n", tag, arch)
		if !strings.Contains(err.Error(), "manifest unknown") && !strings.Contains(err.Error(), "not found") {
			fmt.Fprintf(out, "takt: (pull: %s)\n", lastLines(err.Error(), 2))
		}
	}
	if err := build(); err != nil {
		closeProxy()
		return noop, err
	}
	if addr == "" {
		return noop, nil
	}
	// Push while the job runs; the job ends once the push does, and its log
	// says how it went. Cancelling the job (or its timeout) stops the push.
	var msg bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeProxy()
		pctx, cancel := context.WithTimeout(ctx, PushTimeout)
		defer cancel()
		start := time.Now()
		if err := d.Tag(pctx, tag, remote); err != nil {
			fmt.Fprintf(&msg, "takt: couldn't push %s: %v\n", tag, err)
			return
		}
		defer d.Untag(context.Background(), remote)
		if err := d.Push(pctx, remote); err != nil {
			fmt.Fprintf(&msg, "takt: couldn't push %s to the coordinator's registry (%s); other machines build it themselves\n", tag, lastLines(err.Error(), 2))
			return
		}
		fmt.Fprintf(&msg, "takt: pushed %s (%s) to the coordinator's registry in %s; other machines pull it\n", tag, arch, time.Since(start).Round(time.Second))
	}()
	return func() {
		<-done
		_, _ = out.Write(msg.Bytes())
	}, nil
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
