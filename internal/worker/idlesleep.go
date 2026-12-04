package worker

import (
	"fmt"

	"takt.now/takt/internal/model"
)

// A Windows PC sleeps after 15 minutes idle on mains power out of the box,
// and a sleeping worker drops out of the fleet. Takt holds it awake while a
// job runs (keepSystemAwake), and doesn't put Windows machines to sleep or
// wake them itself, so between jobs Windows' own timer decides. The worker
// says so as a note, with the setting that keeps it in the fleet; Takt
// changes no power setting.

// idleSleepNote is the note for a machine whose power plan sleeps it after
// secs idle on mains power (0: never, no note).
func idleSleepNote(secs uint32) (model.ReadyItem, bool) {
	if secs == 0 {
		return model.ReadyItem{}, false
	}
	return model.ReadyItem{
		What:   "Sleep",
		Detail: fmt.Sprintf("Windows puts this PC to sleep after %s idle, even plugged in, so it leaves the fleet between jobs (it stays awake while a job runs)", idleWords(secs)),
		Fix:    "powercfg /change standby-timeout-ac 0 (or Settings, System, Power, and set sleep when plugged in to Never)",
		Info:   true,
	}, true
}

// idleWords says secs in the words Windows' settings use: "15 minutes".
func idleWords(secs uint32) string {
	switch m := secs / 60; {
	case secs < 60:
		return fmt.Sprintf("%d seconds", secs)
	case m == 1:
		return "1 minute"
	case m%60 == 0 && m >= 60:
		if m == 60 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", m/60)
	default:
		return fmt.Sprintf("%d minutes", m)
	}
}
