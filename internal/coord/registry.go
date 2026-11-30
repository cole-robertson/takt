package coord

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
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
// port. A worker authenticates with its link token; jobs on the
// coordinator's own machine, which has no link, use a token of their own.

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
	c.registryToken = loadOrCreateSecret(filepath.Join(stateDir, "registry-token"))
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
	if c.registryToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(c.registryToken)) == 1 {
		return "local"
	}
	if c.tokens == nil {
		return ""
	}
	return c.tokens.machineFor(tok)
}

// localRegistryAccess is how a job on the coordinator's own machine reaches
// the registry, or nil before the link port is up.
func (c *Coordinator) localRegistryAccess() *registry.Access {
	c.mu.Lock()
	port := c.linkPort
	c.mu.Unlock()
	if c.registry == nil || port == "" || c.linkPin == "" || c.registryToken == "" {
		return nil
	}
	return &registry.Access{URLs: []string{"https://127.0.0.1:" + port}, Pin: c.linkPin, Token: c.registryToken}
}

// withRegistry gives a local job's request the coordinator's registry.
func (c *Coordinator) withRegistry(req worker.ExecRequest) worker.ExecRequest {
	if req.Registry == nil {
		req.Registry = c.localRegistryAccess()
	}
	return req
}

func loadOrCreateSecret(path string) string {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b))
	}
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "takt: %v\n", err)
	}
	return tok
}

// KeepDisksTidy runs the workers' disk policy on the coordinator's own
// machine, which runs no worker service, and collects the registry's
// garbage on the same hourly cadence.
func (c *Coordinator) KeepDisksTidy(ctx context.Context) {
	if c.registry != nil {
		go func() {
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
		}()
	}
	worker.KeepDisksTidy(ctx)
}
