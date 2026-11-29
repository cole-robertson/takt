package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"takt.now/takt/internal/power"
	"time"

	"takt.now/takt/internal/model"
)

// Detecting features, tools, and the package manager runs dozens of
// subprocesses (docker info, xcrun simctl, PATH lookups) and took most of a
// heartbeat on the Mac mini (over two seconds). None of it changes from one
// heartbeat to the next, so the worker keeps it in a cache file and the
// regular probe only measures live numbers.

// StaticProbeTTL is how long cached static probe results are served before a
// refresh is started. A stale cache is still served while a refresh runs in
// the background, so a heartbeat never waits for it.
var StaticProbeTTL = 5 * time.Minute

// staticProbeMaxAge is the age past which a cache is not served at all and the
// probe recomputes it inline (for example after the machine slept for a day).
const staticProbeMaxAge = 2 * time.Hour

type staticProbe struct {
	Key        string              `json:"key"`
	At         time.Time           `json:"at"`
	Features   []string            `json:"features"`
	Tools      []string            `json:"tools"`
	PkgManager string              `json:"pkg_manager"`
	Docker     *model.DockerEngine `json:"docker,omitempty"`
	Power      *power.Info         `json:"power,omitempty"`
}

func staticProbeCachePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".cache", "takt", "probe-static.json")
}

// staticProbeKey changes whenever the takt binary changes, so a new release
// that probes something new never serves an old cache.
func staticProbeKey() string {
	exe, err := os.Executable()
	if err != nil {
		return "unknown"
	}
	st, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	return fmt.Sprintf("%s|%d|%d", exe, st.Size(), st.ModTime().UnixNano())
}

func computeStaticProbe() staticProbe {
	features := probeFeatures()
	docker := ProbeDocker()
	if docker == nil && linuxVMAvailable() {
		docker = linuxVMDocker() // a Mac runs container jobs in its Linux VM, started on demand
		features = append(features, "linux-vm")
	}
	if docker != nil {
		features = append(features, "docker")
	}
	features = appendServiceFeatures(features)
	return staticProbe{
		Docker:     docker,
		Key:        staticProbeKey(),
		At:         time.Now(),
		Features:   features,
		Tools:      probeTools(features),
		PkgManager: probePkgManager(),
		Power:      power.Detect(),
	}
}

func readStaticProbe(path string) (staticProbe, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return staticProbe{}, false
	}
	var sp staticProbe
	if json.Unmarshal(raw, &sp) != nil || sp.At.IsZero() {
		return staticProbe{}, false
	}
	return sp, true
}

func writeStaticProbe(path string, sp staticProbe) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	raw, err := json.Marshal(sp)
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// RefreshStaticProbe recomputes the static probe cache now. It is what
// `takt worker refresh-probe-cache` runs in the background.
func RefreshStaticProbe() {
	path := staticProbeCachePath()
	lock := path + ".lock"
	if st, err := os.Stat(lock); err == nil && time.Since(st.ModTime()) < 2*time.Minute {
		return // another refresh is running
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(lock, []byte(fmt.Sprint(os.Getpid())), 0o600)
	defer os.Remove(lock)
	writeStaticProbe(path, computeStaticProbe())
}

// loadStaticProbe returns cached static probe results, recomputing them inline
// only when there is no usable cache, and refreshing a stale one in the background.
func loadStaticProbe() staticProbe {
	if os.Getenv("TAKT_PROBE_NO_CACHE") == "1" {
		return computeStaticProbe()
	}
	path := staticProbeCachePath()
	sp, ok := readStaticProbe(path)
	age := time.Since(sp.At)
	if !ok || sp.Key != staticProbeKey() || age > staticProbeMaxAge || age < 0 {
		sp = computeStaticProbe()
		writeStaticProbe(path, sp)
		return sp
	}
	if age > StaticProbeTTL {
		startStaticProbeRefresh()
	}
	return sp
}

// startStaticProbeRefresh runs RefreshStaticProbe in a detached process so
// the short-lived `takt worker probe` returns at once.
func startStaticProbeRefresh() {
	exe, err := os.Executable()
	if err != nil || strings.HasSuffix(exe, ".test") {
		// Never re-run a test binary as a worker; refresh inline instead.
		RefreshStaticProbe()
		return
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer devNull.Close()
	cmd := exec.Command(exe, "worker", "refresh-probe-cache")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devNull, devNull, devNull
	detachProcess(cmd)
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}
