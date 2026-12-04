package worker

import (
	"os"
	"testing"
	"time"
)

// TestWSLMissingLive checks that reading a machine without WSL never asks
// wsl.exe's stub, which waits a minute for a key press: it takes seconds,
// and the machine's note says WSL isn't installed. TAKT_WSL_LIVE=missing.
func TestWSLMissingLive(t *testing.T) {
	if os.Getenv("TAKT_WSL_LIVE") != "missing" {
		t.Skip("set TAKT_WSL_LIVE=missing on a Windows without WSL")
	}
	t.Setenv(ephemeralEnv, "")
	start := time.Now()
	h := readWSLHost()
	took := time.Since(start)
	t.Logf("wslHost %+v in %s; service present: %v", h, took.Round(time.Millisecond), wslServicePresent())
	if took > 20*time.Second {
		t.Errorf("reading WSL took %s", took)
	}
	if h.Installed {
		t.Error("WSL reads as installed")
	}
	detectWSLHostFresh(true)
	notes := linuxVMReadiness()
	t.Logf("readiness: %+v", notes)
	if len(notes) != 1 || notes[0].Detail != "WSL isn't installed: Linux jobs won't run here" {
		t.Errorf("readiness: %+v", notes)
	}
}
