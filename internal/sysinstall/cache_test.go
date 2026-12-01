package sysinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestParseEnvLines(t *testing.T) {
	got := parseEnvLines("# a comment\nTAKT_CACHE_DIR=/disk/takt\nexport FOO=\"bar\"\nTAKT_STATE_DIR=$HOME/state\nX=~/x\nnot a line\n", "/home/ann")
	for k, want := range map[string]string{"TAKT_CACHE_DIR": "/disk/takt", "FOO": "bar", "TAKT_STATE_DIR": "/home/ann/state", "X": "/home/ann/x"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	env := parseEnviron([]byte("A=1\x00TAKT_CACHE_DIR=/d\x00"))
	if env["TAKT_CACHE_DIR"] != "/d" || env["A"] != "1" {
		t.Errorf("environ %v", env)
	}
}

// The person's units say first, then their running worker, their user
// manager and their environment.d files; relative paths never count.
func TestFirstDirs(t *testing.T) {
	got := firstDirs(
		map[string]string{"TAKT_STATE_DIR": "rel"},
		map[string]string{"TAKT_CACHE_DIR": "/running/takt/"},
		map[string]string{"TAKT_CACHE_DIR": "/manager/takt", "TAKT_STATE_DIR": "/s"},
	)
	if got["TAKT_CACHE_DIR"] != "/running/takt" || got["TAKT_STATE_DIR"] != "/s" {
		t.Errorf("%v", got)
	}
}

func TestEnvironmentD(t *testing.T) {
	home := t.TempDir()
	d := filepath.Join(home, ".config", "environment.d")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(d, "10-a.conf"), []byte("TAKT_CACHE_DIR=/first\n"), 0o644)
	_ = os.WriteFile(filepath.Join(d, "takt.conf"), []byte("TAKT_CACHE_DIR=/later/takt\n"), 0o644)
	if got := environmentD(home)["TAKT_CACHE_DIR"]; got != "/later/takt" {
		t.Errorf("environment.d: %q", got)
	}
}

func TestPlistEnv(t *testing.T) {
	got := plistEnv(`<key>EnvironmentVariables</key><dict><key>PATH</key><string>/x</string><key>TAKT_CACHE_DIR</key>
  <string>/Volumes/Big/takt</string></dict>`)
	if got["TAKT_CACHE_DIR"] != "/Volumes/Big/takt" || len(got) != 1 {
		t.Errorf("%v", got)
	}
}

// A cache on a disk of its own stays where it is; one in the person's home
// (which the account can't reach into) doesn't.
func TestKeepCacheInPlace(t *testing.T) {
	for _, tc := range []struct {
		dir  string
		keep bool
	}{
		{"/mnt/big/takt", true},
		{"/home/ann/.cache/takt", false},
		{"/home/ann/big/takt", false},
		{"/home/annex/takt", true},
		{"", false},
	} {
		if got := keepCacheInPlace(tc.dir, "/home/ann"); got != tc.keep {
			t.Errorf("%q: keep %v, want %v", tc.dir, got, tc.keep)
		}
	}
}

func TestApplyCacheOption(t *testing.T) {
	if got, note, err := applyCacheOption("", "/var/cache/takt"); got != "/var/cache/takt" || note != "" || err != nil {
		t.Errorf("no option: %q %q %v", got, note, err)
	}
	if got, note, _ := applyCacheOption("/mnt/big/takt", filepath.Join(t.TempDir(), "none")); got != "/mnt/big/takt" || note != "" {
		t.Errorf("fresh: %q %q", got, note)
	}
	old := t.TempDir()
	_ = os.WriteFile(filepath.Join(old, "x"), nil, 0o644)
	if _, note, _ := applyCacheOption("/mnt/big/takt", old); !strings.Contains(note, old) {
		t.Errorf("a cache left behind isn't said: %q", note)
	}
}

// pkexec names who ran it by uid; sudo by name, which comes first.
func TestInvokingUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo and pkexec are Unix's")
	}
	t.Setenv("SUDO_USER", "")
	t.Setenv("PKEXEC_UID", strconv.Itoa(os.Getuid()))
	me, err := exec.Command("id", "-un").Output()
	if err != nil {
		t.Skip("no id(1)")
	}
	if got := InvokingUser(); got != strings.TrimSpace(string(me)) {
		t.Errorf("under pkexec: %q, want %q", got, me)
	}
	t.Setenv("SUDO_USER", "ann")
	if got := InvokingUser(); got != "ann" {
		t.Errorf("under sudo: %q", got)
	}
	t.Setenv("SUDO_USER", "")
	t.Setenv("PKEXEC_UID", "")
	if got := InvokingUser(); got != "" {
		t.Errorf("neither: %q", got)
	}
}
