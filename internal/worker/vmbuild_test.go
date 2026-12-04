package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"takt.now/takt/internal/registry"
)

func fakeCoordinator(files, headers map[string]string, calls *int) coordGetter {
	return func(_ context.Context, path string) (*http.Response, error) {
		*calls++
		body, ok := files[path]
		if !ok {
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("no such build"))}, nil
		}
		h := http.Header{}
		for k, v := range headers {
			h.Set(k, v)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

// The host stages the coordinator's build for Linux once per version, and
// the VM installs it from there: the VM never reaches the coordinator for
// it (a Windows coordinator's 127.0.0.1:7743 is the WSL distro itself).
func TestStageVMBuildFetchesOncePerVersion(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	get := fakeCoordinator(map[string]string{"/bin/takt-linux-amd64": "linux build"}, map[string]string{"X-Takt-Version": "0.1.0"}, &calls)
	p, err := stageVMBuild(context.Background(), get, dir, "amd64", "0.1.0", false)
	if err != nil {
		t.Fatal(err)
	}
	if p != filepath.Join(dir, "takt-linux-amd64") {
		t.Errorf("path %s", p)
	}
	if b, _ := os.ReadFile(p); string(b) != "linux build" {
		t.Errorf("content %q", b)
	}
	if _, err := stageVMBuild(context.Background(), get, dir, "amd64", "0.1.0", false); err != nil || calls != 1 {
		t.Errorf("second stage: %v, %d calls", err, calls)
	}
	// A new version is fetched again.
	get = fakeCoordinator(map[string]string{"/bin/takt-linux-amd64": "newer"}, map[string]string{"X-Takt-Version": "0.2.0"}, &calls)
	if _, err := stageVMBuild(context.Background(), get, dir, "amd64", "0.2.0", false); err != nil || calls != 2 {
		t.Errorf("new version: %v, %d calls", err, calls)
	}
	if b, _ := os.ReadFile(p); string(b) != "newer" {
		t.Errorf("content %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestStageVMBuildRefusesAnotherVersionAndSaysWhy(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	get := fakeCoordinator(map[string]string{"/bin/takt-linux-amd64": "old"}, map[string]string{"X-Takt-Version": "0.0.9"}, &calls)
	_, err := stageVMBuild(context.Background(), get, dir, "amd64", "0.1.0", false)
	if err == nil || !strings.Contains(err.Error(), "serves takt 0.0.9 for Linux, not this worker's 0.1.0") {
		t.Fatalf("%v", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "takt-linux-amd64")); serr == nil {
		t.Error("staged the wrong version")
	}
	_, err = stageVMBuild(context.Background(), get, dir, "arm64", "0.1.0", false)
	if err == nil || !strings.Contains(err.Error(), "404 Not Found no such build") {
		t.Fatalf("%v", err)
	}
	down := func(context.Context, string) (*http.Response, error) { return nil, errors.New("connection refused") }
	if _, err := stageVMBuild(context.Background(), down, dir, "amd64", "0.1.0", false); err == nil || !strings.Contains(err.Error(), "getting takt 0.1.0 for Linux from the coordinator: connection refused") {
		t.Fatalf("%v", err)
	}
}

// A canary stages the coordinator's staged build beside the live one.
func TestStageVMBuildCanary(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	get := fakeCoordinator(map[string]string{"/bin/canary/takt-linux-arm64": "canary"}, map[string]string{"X-Takt-Canary-Version": "0.2.0-rc"}, &calls)
	p, err := stageVMBuild(context.Background(), get, dir, "arm64", "0.2.0-rc", true)
	if err != nil || filepath.Base(p) != "takt-linux-arm64-canary" {
		t.Fatalf("%s %v", p, err)
	}
	if _, err := stageVMBuild(context.Background(), get, dir, "arm64", "0.3.0", true); err == nil || !strings.Contains(err.Error(), `staged takt "0.2.0-rc" for Linux, not "0.3.0"`) {
		t.Fatalf("%v", err)
	}
}

func TestParseDefaultGateway(t *testing.T) {
	// WSL 2's NAT: the default route goes to Windows, here 172.31.112.1.
	route := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t0070FFAC\t00000000\t0001\t0\t0\t0\t00F0FFFF\t0\t0\t0\n" +
		"eth0\t00000000\t0170FFAC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
	if got := parseDefaultGateway(route); got != "172.255.112.1" {
		t.Errorf("gateway %q", got)
	}
	if got := parseDefaultGateway("Iface\tDestination\tGateway\n"); got != "" {
		t.Errorf("no route: %q", got)
	}
}

// In a Linux VM the coordinator's loopback addresses are tried as they are
// (WSL's mirrored mode shares Windows' loopback), then at the gateway,
// which is the host in WSL 2's NAT and in a Tart VM. Other addresses stay.
func TestVMRegistryAccessAddsTheGatewayForLoopback(t *testing.T) {
	acc := registry.Access{URLs: []string{"https://127.0.0.1:7743", "https://coord.local:7743", "https://[::1]:7743", "https://localhost:7743"}, Pin: "p", Token: "t"}
	got := vmRegistryAccess(acc, "172.22.112.1")
	want := []string{"https://127.0.0.1:7743", "https://172.22.112.1:7743", "https://coord.local:7743", "https://[::1]:7743", "https://localhost:7743"}
	if !slices.Equal(got.URLs, want) {
		t.Errorf("urls %v", got.URLs)
	}
	if got.Pin != "p" || got.Token != "t" {
		t.Errorf("access %+v", got)
	}
	if same := vmRegistryAccess(acc, ""); !slices.Equal(same.URLs, acc.URLs) {
		t.Errorf("no gateway: %v", same.URLs)
	}
	remote := registry.Access{URLs: []string{"https://192.168.1.5:7743"}}
	if got := vmRegistryAccess(remote, "172.22.112.1"); !slices.Equal(got.URLs, remote.URLs) {
		t.Errorf("remote coordinator: %v", got.URLs)
	}
}
