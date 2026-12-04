package power

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// SetupFile is where a whole-machine install records, in its state
// directory, what it changed so the machine can sleep and wake: the values
// it found before (takt uninstall puts them back) and what the last setup
// or repair achieved (the worker reads that where it can't read the card
// itself, without root).
const SetupFile = "power.json"

// Setup is that record.
type Setup struct {
	// Iface is the wired interface it set Wake-on-LAN on (Linux).
	Iface string `json:"iface,omitempty"`
	// WolBefore is the card's Wake-on-LAN options before (ethtool's bits).
	WolBefore *uint32 `json:"wol_before,omitempty"`
	// WakeupBefore is the device's power/wakeup before: enabled or disabled.
	WakeupBefore string `json:"wakeup_before,omitempty"`
	// NMConnection is NetworkManager's connection on Iface, and NMWolBefore
	// its 802-3-ethernet.wake-on-lan before.
	NMConnection string `json:"nm_connection,omitempty"`
	NMWolBefore  string `json:"nm_wol_before,omitempty"`
	// WompBefore is a Mac's "Wake for network access" before, by power
	// source as pmset -g custom lists them ("AC Power": "0").
	WompBefore map[string]string `json:"womp_before,omitempty"`

	// Magic says Wake-on-LAN was on for magic packets on Iface after the
	// last setup or repair; Failed is why turning it on failed.
	Magic  bool   `json:"magic,omitempty"`
	Failed string `json:"failed,omitempty"`
}

// ReadSetup reads the record in state; ok is false when there is none.
func ReadSetup(state string) (s Setup, ok bool) {
	data, err := os.ReadFile(filepath.Join(state, SetupFile))
	if err != nil || json.Unmarshal(data, &s) != nil {
		return Setup{}, false
	}
	return s, true
}

// WriteSetup writes the record in state, readable by the worker.
func WriteSetup(state string, s Setup) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(state, SetupFile), append(data, '\n'), 0o644)
}
