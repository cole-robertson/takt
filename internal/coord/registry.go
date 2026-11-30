package coord

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/registry"
	"takt.now/takt/internal/worker"
)

// The coordinator serves its image registry at /v2/ on the workers' TLS
// port. A worker authenticates with its link token.

// registryDir is where the registry keeps blobs: in Takt's cache directory
// (TAKT_CACHE_DIR moves it, with the other things Takt can rebuild) for a
// coordinator with the usual state, beside the state for one given its own
// (a test, or a second coordinator on the machine).
func registryDir(stateDir string) string {
	if stateDir == DefaultStateDir() {
		return filepath.Join(paths.CacheDir(), "registry")
	}
	return filepath.Join(stateDir, "registry")
}

func (c *Coordinator) setUpRegistry(stateDir string) {
	dir := registryDir(stateDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "takt: no image registry (%v); workers build images themselves\n", err)
		return
	}
	c.registry = &registry.Server{
		Dir:  dir,
		Auth: c.registryAuth,
		OnUse: func(machine, repo, tag string, pushed bool) {
			_ = c.store.RecordImageUse(repo, tag, machine, pushed, time.Now())
		},
		OnRemove: func(repo, tag string) { _ = c.store.ForgetImageTag(repo, tag) },
	}
	go c.registry.GC()
}

// registryAuth names the machine behind a registry request's token.
func (c *Coordinator) registryAuth(r *http.Request) string {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" {
		return ""
	}
	if c.tokens == nil {
		return ""
	}
	return c.tokens.machineFor(tok)
}

// CollectRegistryGarbage collects the registry's garbage hourly, as the
// workers tidy their disks.
func (c *Coordinator) CollectRegistryGarbage(ctx context.Context) {
	if c.registry == nil {
		return
	}
	t := time.NewTicker(worker.DiskTidyEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.registry.GC()
		}
	}
}
