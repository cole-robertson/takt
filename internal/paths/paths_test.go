package paths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeEnv(goos string, vars map[string]string, dirs ...string) env {
	have := map[string]bool{}
	for _, d := range dirs {
		have[d] = true
	}
	return env{
		goos:   goos,
		getenv: func(k string) string { return vars[k] },
		home:   "/home/u",
		exists: func(p string) bool { return have[p] },
	}
}

func TestDefaultDirsPerOS(t *testing.T) {
	for _, tc := range []struct {
		goos         string
		vars         map[string]string
		state, cache string
	}{
		{"linux", nil, "/home/u/.local/state/takt", "/home/u/.cache/takt"},
		{"linux", map[string]string{"XDG_STATE_HOME": "/x/state", "XDG_CACHE_HOME": "/x/cache"}, "/x/state/takt", "/x/cache/takt"},
		// Relative XDG paths are invalid per the spec and ignored.
		{"linux", map[string]string{"XDG_STATE_HOME": "rel", "XDG_CACHE_HOME": "rel"}, "/home/u/.local/state/takt", "/home/u/.cache/takt"},
		{"freebsd", nil, "/home/u/.local/state/takt", "/home/u/.cache/takt"},
		{"darwin", nil, "/home/u/Library/Application Support/takt", "/home/u/Library/Caches/takt"},
		{"windows", map[string]string{"LOCALAPPDATA": "/c/Users/u/AppData/Local"}, "/c/Users/u/AppData/Local/takt/state", "/c/Users/u/AppData/Local/takt/cache"},
		{"windows", nil, "/home/u/AppData/Local/takt/state", "/home/u/AppData/Local/takt/cache"},
	} {
		e := fakeEnv(tc.goos, tc.vars)
		if got := stateDir(e); got != filepath.FromSlash(tc.state) {
			t.Errorf("%s %v: state %q, want %q", tc.goos, tc.vars, got, tc.state)
		}
		if got := cacheDir(e); got != filepath.FromSlash(tc.cache) {
			t.Errorf("%s %v: cache %q, want %q", tc.goos, tc.vars, got, tc.cache)
		}
	}
}

// One variable each moves the state and the cache, on every OS.
func TestOverrides(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		e := fakeEnv(goos, map[string]string{"TAKT_STATE_DIR": "/s", "TAKT_CACHE_DIR": "/big/takt"}, "/home/u/.local/state/takt")
		if got := stateDir(e); got != "/s" {
			t.Errorf("%s: state %q", goos, got)
		}
		if got := cacheDir(e); got != "/big/takt" {
			t.Errorf("%s: cache %q", goos, got)
		}
		if got := defaultCacheDir(e); got == "/big/takt" {
			t.Errorf("%s: the default cache dir follows TAKT_CACHE_DIR", goos)
		}
	}
}

// A machine that kept its state in ~/.local/state/takt keeps it there, so an
// upgrade loses no database, tokens or worker key.
func TestLegacyStateDirKept(t *testing.T) {
	legacy := "/home/u/.local/state/takt"
	for _, tc := range []struct {
		goos string
		vars map[string]string
		new  string
	}{
		{"darwin", nil, "/home/u/Library/Application Support/takt"},
		{"windows", map[string]string{"LOCALAPPDATA": "/l"}, "/l/takt/state"},
		{"linux", map[string]string{"XDG_STATE_HOME": "/x"}, "/x/takt"},
	} {
		if got := stateDir(fakeEnv(tc.goos, tc.vars, legacy)); got != legacy {
			t.Errorf("%s: with only the old directory, state %q, want %q", tc.goos, got, legacy)
		}
		// The new dir appearing (a cache or probe file) doesn't switch an
		// upgraded machine over: on 2026-11-30 a Mac lost its worker key so.
		if got := stateDir(fakeEnv(tc.goos, tc.vars, legacy, tc.new)); got != legacy {
			t.Errorf("%s: with an empty new dir, state %q, want %q", tc.goos, got, legacy)
		}
		if got := stateDir(fakeEnv(tc.goos, tc.vars, legacy, tc.new, tc.new+"/worker.key")); got != tc.new {
			t.Errorf("%s: with a worker key in the new dir, state %q, want %q", tc.goos, got, tc.new)
		}
	}
}

// A system install moves the state and the cache for everyone on the
// machine; the environment variables still win.
func TestSystemInstall(t *testing.T) {
	sys := SystemLayout("linux")
	e := fakeEnv("linux", nil, "/home/u/.local/state/takt")
	e.system = func() (System, bool) { return sys, true }
	if got := stateDir(e); got != "/var/lib/takt/state" {
		t.Errorf("state %q", got)
	}
	if got := cacheDir(e); got != "/var/cache/takt" {
		t.Errorf("cache %q", got)
	}
	e.getenv = func(k string) string { return map[string]string{"TAKT_STATE_DIR": "/s", "TAKT_CACHE_DIR": "/c"}[k] }
	if stateDir(e) != "/s" || cacheDir(e) != "/c" || defaultCacheDir(e) != "/var/cache/takt" {
		t.Errorf("overrides: %q %q %q", stateDir(e), cacheDir(e), defaultCacheDir(e))
	}
}

func TestReadSystem(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "system.json")
	if _, ok := readSystem(p); ok {
		t.Fatal("no marker reads as a system install")
	}
	if err := os.WriteFile(p, []byte(`{"account":"takt","state":"/s","cache":"/c","users":["ann"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, ok := readSystem(p)
	if !ok || s.State != "/s" || s.Users[0] != "ann" {
		t.Fatalf("%+v %v", s, ok)
	}
	if err := os.WriteFile(p, []byte(`{"account":"takt"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readSystem(p); ok {
		t.Fatal("a marker without dirs counts")
	}
}

// Under go test, and in the takt processes a test starts, the machine's
// own system install is never read; a test names its own marker.
func TestRealMarkerIgnoredInTests(t *testing.T) {
	if os.Getenv(systemMarkerEnv) != "none" {
		t.Fatalf("%s is %q under go test", systemMarkerEnv, os.Getenv(systemMarkerEnv))
	}
	if m := SystemMarker(); m == "/etc/takt/system.json" || strings.Contains(m, "ProgramData") {
		t.Fatalf("the real marker under go test: %s", m)
	}
	p := filepath.Join(t.TempDir(), "system.json")
	if err := os.WriteFile(p, []byte(`{"account":"takt","state":"/s","cache":"/c"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(systemMarkerEnv, p)
	ReloadSystem()
	if s, ok := SystemInstall(); !ok || s.State != "/s" {
		t.Fatalf("a named marker: %+v %v", s, ok)
	}
	t.Setenv(systemMarkerEnv, "none")
	ReloadSystem()
	if _, ok := SystemInstall(); ok {
		t.Fatal("a marker read under none")
	}
}
