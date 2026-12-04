package coord

import (
	"os"
	"os/user"
	"sync"
	"time"

	"takt.now/takt/internal/install"
	"takt.now/takt/internal/paths"
)

// The dashboard's first steps end with "Start a new agent session. It
// already knows Takt.", which was false where the installer found no
// coding agent. The status says whether one on this machine has Takt's
// skill, read at most every half minute: status is asked often.

var taught struct {
	sync.Mutex
	at time.Time
	ok bool
}

// agentsTaught says whether a coding agent of the person this coordinator
// runs as has Takt's skill.
func agentsTaught() bool {
	taught.Lock()
	defer taught.Unlock()
	if time.Since(taught.at) < 30*time.Second {
		return taught.ok
	}
	taught.ok, taught.at = false, time.Now()
	for _, home := range peopleHomes() {
		if install.SkillInstalled(home) {
			taught.ok = true
		}
	}
	return taught.ok
}

// peopleHomes are the homes of the people who use Takt here: this
// process's own, or, for a whole-machine install, which runs as an
// account of its own, its people's.
func peopleHomes() []string {
	if sys, ok := paths.SystemInstall(); ok {
		var homes []string
		for _, name := range sys.Users {
			if u, err := user.Lookup(name); err == nil {
				homes = append(homes, u.HomeDir)
			}
		}
		return homes
	}
	if home, err := os.UserHomeDir(); err == nil {
		return []string{home}
	}
	return nil
}
