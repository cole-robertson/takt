package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/model"
)

// A Windows machine offers container jobs only once its Linux VM, Takt's
// WSL 2 distro, has been set up and its last setup worked: its worker sets
// it up by itself as soon as WSL 2 runs and the Linux VM is on, and tries
// again after a failure, while its readiness says why it can't take them.
// A job that found it broken once was lost with "infra failure", and the
// machine still said it was ready and offered linux.

// linuxVMSetupRetry is how long after a failed setup the worker tries
// again by itself; takt doctor and takt status, which ask the machine to
// check again, try at once.
const linuxVMSetupRetry = 10 * time.Minute

// linuxVMSetup is what the worker remembers of its Linux VM's setups, in
// linux-vm/setup.json.
type linuxVMSetup struct {
	Done    bool      `json:"done,omitempty"`  // a setup has worked here
	Error   string    `json:"error,omitempty"` // why the last one failed, "" when it worked
	At      time.Time `json:"at"`
	Version string    `json:"version,omitempty"` // the worker's build that tried it: another tries again at once
}

func linuxVMSetupPath() string { return filepath.Join(linuxVMStateDir(), "setup.json") }

func loadLinuxVMSetup() linuxVMSetup {
	var st linuxVMSetup
	if raw, err := os.ReadFile(linuxVMSetupPath()); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

// recordLinuxVMSetup remembers how a setup went: err nil when it worked.
func recordLinuxVMSetup(err error, now time.Time) {
	st := loadLinuxVMSetup()
	st.At, st.Version = now, model.BuildVersion
	if err == nil {
		st.Done, st.Error = true, ""
	} else {
		st.Error = strings.TrimSpace(err.Error())
	}
	raw, _ := json.Marshal(st)
	p := linuxVMSetupPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o644) == nil {
		_ = os.Rename(tmp, p)
	}
}

// linuxVMSetupPlan is what a Windows machine's Linux VM setup means now.
type linuxVMSetupPlan struct {
	Ready bool             // container jobs may come: a setup worked, and the last one too
	Note  *model.ReadyItem // what readiness says, when not Ready
	Start bool             // the worker starts a setup now
}

// planLinuxVMSetup says, from what the worker remembers (st), whether a
// setup runs now (running), and whether someone asked the machine to
// check again (fresh), whether its Linux VM takes jobs, what its
// readiness says, and whether to set it up now. It is about WSL 2
// working already: what WSL itself lacks comes first.
func planLinuxVMSetup(st linuxVMSetup, running, fresh bool, now time.Time) linuxVMSetupPlan {
	note := func(detail string) *model.ReadyItem {
		return &model.ReadyItem{What: "Linux VM", Detail: detail, Blocking: true}
	}
	switch {
	case running && st.Error != "":
		return linuxVMSetupPlan{Note: note("setting up WSL 2 distro " + LinuxVMName + " again, after: " + st.Error)}
	case running:
		return linuxVMSetupPlan{Note: note("setting up WSL 2 distro " + LinuxVMName + " (once, a few minutes)")}
	case st.Error != "":
		next := st.At.Add(linuxVMSetupRetry)
		// A worker that has updated itself since tries at once: a build
		// the coordinator didn't serve yet is a common reason.
		start := fresh || !now.Before(next) || st.Version != model.BuildVersion
		when := "Takt tries again in " + untilWords(next.Sub(now)) + ", or when takt doctor runs"
		if start {
			when = "Takt tries again now"
		}
		return linuxVMSetupPlan{Note: note(model.SetupFailed + st.Error + "; " + when), Start: start}
	case !st.Done:
		return linuxVMSetupPlan{Note: note("setting up WSL 2 distro " + LinuxVMName + " (once, a few minutes)"), Start: true}
	}
	return linuxVMSetupPlan{Ready: true}
}
