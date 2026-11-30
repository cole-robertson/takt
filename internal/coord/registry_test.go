package coord

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/registry"
	"takt.now/takt/internal/worker"
)

func TestTheRegistryTakesWorkerAndLocalTokensOnTheLinkPort(t *testing.T) {
	state := t.TempDir()
	c, err := New(Config{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := registryDir(state); got != filepath.Join(state, "registry") {
		t.Fatalf("a test state dir put the registry at %s", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.registry.FreeBytes = func(string) (uint64, bool) { return 1 << 40, true }
	go func() { _ = c.ServeLink(ctx, "127.0.0.1:0") }()
	var local *registry.Access
	for i := 0; local == nil && i < 200; i++ {
		time.Sleep(5 * time.Millisecond)
		local = c.withRegistry(worker.ExecRequest{}).Registry
	}
	if local == nil {
		t.Fatal("a job on the coordinator's machine got no registry access")
	}
	tok, _ := c.tokens.mint()
	if _, err := c.tokens.auth(tok, link.Hello{Machine: "gpubox"}); err != nil {
		t.Fatal(err)
	}
	urls := local.URLs

	if _, err := registry.OpenProxy(ctx, registry.Access{URLs: urls, Pin: c.linkPin, Token: "tkj_unknown"}); err == nil {
		t.Fatal("an unknown token reached the registry")
	}

	// gpubox pushes an image; the coordinator's own machine pulls it.
	p, err := registry.OpenProxy(ctx, registry.Access{URLs: urls, Pin: c.linkPin, Token: tok})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cfg := []byte(`{"architecture":"amd64","os":"linux"}`)
	sum := sha256.Sum256(cfg)
	d := "sha256:" + hex.EncodeToString(sum[:])
	resp, err := http.Post("http://"+p.Addr+"/v2/takt/chatwithwork/blobs/uploads/?digest="+d, "application/octet-stream", bytes.NewReader(cfg))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("monolithic upload: %v %v", err, resp)
	}
	m := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"digest":%q},"layers":[]}`, d)
	req, _ := http.NewRequest(http.MethodPut, "http://"+p.Addr+"/v2/takt/chatwithwork/manifests/abc-amd64", strings.NewReader(m))
	if resp, err = http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("manifest: %v %v", err, resp)
	}

	lp, err := registry.OpenProxy(ctx, *local)
	if err != nil {
		t.Fatal(err)
	}
	defer lp.Close()
	if resp, err = http.Get("http://" + lp.Addr + "/v2/takt/chatwithwork/manifests/abc-amd64"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("local pull: %v %v", err, resp)
	}
	warm, _ := c.store.WarmImages()
	if fmt.Sprint(warm["takt/chatwithwork"]) != "map[gpubox:true local:true]" {
		t.Fatalf("warm = %v", warm)
	}
}
