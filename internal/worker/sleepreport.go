package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"takt.now/takt/internal/model"
	"takt.now/takt/internal/paths"
)

// A worker keeps what happened the last time it asked the OS to sleep, and
// sends it with every probe, so the coordinator can tell a machine that
// slept from one whose OS refused or that came straight back.

func sleepAttemptPath() string { return filepath.Join(paths.DefaultCacheDir(), "last-sleep.json") }

func saveSleepAttempt(a model.SleepAttempt) {
	raw, err := json.Marshal(a)
	if err != nil {
		return
	}
	p := sleepAttemptPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

// loadSleepAttempt is the last attempt, if it was in the past day.
func loadSleepAttempt() *model.SleepAttempt {
	raw, err := os.ReadFile(sleepAttemptPath())
	if err != nil {
		return nil
	}
	var a model.SleepAttempt
	if json.Unmarshal(raw, &a) != nil || a.At.IsZero() || time.Since(a.At) > 24*time.Hour {
		return nil
	}
	return &a
}
