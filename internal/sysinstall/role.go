package sysinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/paths"
)

// A move to the system install keeps the machine's role: a machine whose
// worker belongs to another machine's fleet gets the worker service only,
// never a coordinator of its own (which would advertise itself as a fleet
// and run a reaper). A coordinator goes only where one ran, or where asked.

// WorkerOf is the coordinator URL this machine's worker belongs to when
// that coordinator is on another machine, from the system install's
// worker config or else person's per-user one; "" when the machine is a
// coordinator's own, or hasn't joined.
func WorkerOf(person string) string {
	for _, p := range workerConfigs(person) {
		if url, pin := configURL(p); url != "" {
			if link.IsLocalURL(url) || ownsPin(person, pin) {
				return ""
			}
			return url
		}
	}
	return ""
}

// JoinsElsewhere says whether a join to url (pinned to pin) is to another
// machine's coordinator: not a local address, nor a coordinator key kept
// here.
func JoinsElsewhere(url, pin string) bool {
	return url != "" && !link.IsLocalURL(url) && !ownsPin("", pin)
}

// ownsPin says whether a coordinator key on this machine (the system
// install's, or the person's per-user one) is the one pin names.
func ownsPin(person, pin string) bool {
	var dirs []string
	if sys, ok := paths.SystemInstall(); ok {
		dirs = append(dirs, sys.State)
	}
	if home, _, _, err := LookupPerson(person); err == nil && person != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "state", "takt"), filepath.Join(home, "Library", "Application Support", "takt"), filepath.Join(home, "AppData", "Local", "takt", "state"))
	}
	for _, d := range dirs {
		if own, ok := link.OwnPin(d); ok && own == pin {
			return true
		}
	}
	return false
}

func workerConfigs(person string) []string {
	var out []string
	if sys, ok := paths.SystemInstall(); ok {
		out = append(out, filepath.Join(sys.State, "worker.json"))
	}
	if person == "" || person == "root" {
		return out
	}
	home, _, _, err := LookupPerson(person)
	if err != nil {
		return out
	}
	out = append(out, filepath.Join(home, ".config", "takt", "worker.json"))
	if runtime.GOOS == "darwin" {
		out = append(out, filepath.Join(home, "Library", "Application Support", "takt", "worker.json"))
	}
	if runtime.GOOS == "windows" {
		out = append(out, filepath.Join(home, "AppData", "Roaming", "takt", "worker.json"))
	}
	return out
}

func configURL(path string) (url, pin string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	var cfg struct {
		URL string `json:"url"`
		Pin string `json:"pin"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return "", ""
	}
	return cfg.URL, cfg.Pin
}
