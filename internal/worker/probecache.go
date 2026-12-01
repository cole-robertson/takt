package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"takt.now/takt/internal/power"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// Detecting features, tools, and the package manager runs dozens of
// subprocesses (docker info, xcrun simctl, PATH lookups) and took most of a
// heartbeat on a Mac mini (over two seconds). None of it changes from one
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
	Key      string              `json:"key"`
	At       time.Time           `json:"at"`
	Features []string            `json:"features"`
	Docker   *model.DockerEngine `json:"docker,omitempty"`
}

func staticProbeCachePath() string {
	return filepath.Join(paths.DefaultCacheDir(), "probe-static.json")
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
	if docker == nil && linuxVMOn() && linuxVMAvailable() {
		// A Mac runs container jobs in its Linux VM, a Windows machine in its
		// WSL 2 distro, started on demand.
		docker = linuxVMDocker()
		features = append(features, "linux-vm")
		if runtime.GOOS == "windows" {
			features = append(slices.DeleteFunc(features, func(f string) bool { return f == "docker" }), "linux")
		}
	}
	if docker != nil {
		features = append(features, "docker")
	}
	features = appendServiceFeatures(features)
	return staticProbe{
		Docker:   docker,
		Key:      staticProbeKey(),
		At:       time.Now(),
		Features: features,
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

// Power settings change under a running worker: someone installs the polkit
// rule or turns Wake-on-LAN on, and Takt must see it without a restart. So
// power is detected apart from the static probe, again whenever its result
// is older than PowerProbeTTL (a few quick commands), and at once when the
// coordinator asks to check again.

// PowerProbeTTL is how long a power reading is reused.
var PowerProbeTTL = 2 * time.Minute

// detectPower is power.Detect; tests replace it.
var detectPower = power.Detect

type powerProbe struct {
	At    time.Time   `json:"at"`
	Power *power.Info `json:"power,omitempty"`
}

func powerProbeCachePath() string {
	return filepath.Join(filepath.Dir(staticProbeCachePath()), "probe-power.json")
}

// loadPower returns this machine's power settings: the cached reading while
// it is fresh, else (or when fresh is set) a new one.
func loadPower(fresh bool) *power.Info {
	path := powerProbeCachePath()
	if !fresh && os.Getenv("TAKT_PROBE_NO_CACHE") != "1" {
		if raw, err := os.ReadFile(path); err == nil {
			var pp powerProbe
			if json.Unmarshal(raw, &pp) == nil && pp.Power != nil {
				if age := time.Since(pp.At); age >= 0 && age < PowerProbeTTL {
					return pp.Power
				}
			}
		}
	}
	info := detectPower()
	if raw, err := json.Marshal(powerProbe{At: time.Now(), Power: info}); err == nil {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
		if os.WriteFile(tmp, raw, 0o600) == nil {
			_ = os.Rename(tmp, path)
		}
	}
	return info
}
