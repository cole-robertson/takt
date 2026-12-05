package sysinstall

import (
	"fmt"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/paths"
)

// The system units on Linux. The services run as Takt's account under the
// system manager, in takt.slice, from boot. The jobs' own scopes (--here
// jobs, image pushes) and libvirt's session for Windows VMs live in that
// account's user manager, which systemd starts at boot because the account
// lingers: the worker reaches it through XDG_RUNTIME_DIR, so it starts them
// as it always has (systemd-run --user), in takt-jobs.slice there. Container
// jobs run in takt-containers.slice, which is a system slice already.
// The people's own agent sessions stay in their user managers'
// takt-agents.slice (takt protect).

// unitEnv is the environment both services run with: the account's home,
// and its user manager's runtime directory and bus.
func unitEnv(sys paths.System, uid int) string {
	rt := fmt.Sprintf("/run/user/%d", uid)
	return fmt.Sprintf(`Environment=HOME=%s
Environment=XDG_RUNTIME_DIR=%s
Environment=DBUS_SESSION_BUS_ADDRESS=unix:path=%s/bus
Environment=PATH=%s:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
`, sys.Home, rt, rt, filepath.Join(sys.Home, ".local", "bin"))
}

// exitRemoved is the worker's exit status once it was removed from its
// coordinator (or never joined): the service manager doesn't start it
// again until it joins.
const exitRemoved = 78

// unitHeader opens a service unit with what it is and how to look after
// it, so systemctl cat explains the unit.
func unitHeader(what, unit string) string {
	return fmt.Sprintf(`# %[1]s
# Written by Takt's installer. takt uninstall removes it, and installing
# Takt again writes it anew, so change a setting in a drop-in, which stays:
#   sudo systemctl edit %[2]s
# Its log: journalctl -u %[2]s
`, what, unit)
}

// sliceComment says why the services run in takt.slice.
const sliceComment = `# takt.slice gives Takt half the CPU and IO weight of everything else, so
# the people using this machine come first.
`

// WorkerUnit is takt-worker.service.
func WorkerUnit(sys paths.System, uid int) string {
	return unitHeader("Takt's worker: it runs the jobs the coordinator sends this machine.", "takt-worker") + fmt.Sprintf(`[Unit]
Description=Takt worker: runs the jobs the coordinator sends
Documentation=%[6]s
# The account's user manager holds the jobs' own scopes.
After=network-online.target user@%[2]d.service
Wants=network-online.target user@%[2]d.service

[Service]
User=%[1]s
Group=%[1]s
%[3]s# As root (+) before each start, and never holding it up (-): put back the
# sudo rule, polkit rule and slice an update to this build may need.
ExecStartPre=-+%[4]s system repair
# Where a package manager installed takt, repair also has it install the
# coordinator's version when the worker asked for it, which can take minutes.
TimeoutStartSec=15min
ExecStart=%[4]s worker serve
Restart=always
RestartSec=3
# %[5]d: this machine was removed from its fleet. It stays stopped until it
# joins again.
RestartPreventExitStatus=%[5]d
SuccessExitStatus=%[5]d
%[7]sSlice=takt.slice

[Install]
WantedBy=multi-user.target
`, sys.Account, uid, unitEnv(sys, uid), sys.ServiceProgram(), exitRemoved, paths.ServiceDocs, sliceComment)
}

// CoordinatorUnit is takt.service.
func CoordinatorUnit(sys paths.System, uid int) string {
	return unitHeader("Takt's coordinator: it holds the fleet's queue and decides where each job runs.", "takt") + fmt.Sprintf(`[Unit]
Description=Takt coordinator: places the fleet's jobs
Documentation=%[4]s
After=network-online.target
Wants=network-online.target

[Service]
User=%[1]s
Group=%[1]s
%[2]sExecStart=%[3]s serve
Restart=on-failure
RestartSec=3
# 78: another coordinator already runs for this machine's fleet. Its log
# says which.
RestartPreventExitStatus=78
%[5]sSlice=takt.slice

[Install]
WantedBy=multi-user.target
`, sys.Account, unitEnv(sys, uid), sys.ServiceProgram(), paths.ServiceDocs, sliceComment)
}

// SystemSlice is the system's takt.slice the services run in: they yield
// to everything else on the machine for CPU and IO.
const SystemSlice = `# Takt's services run in this slice, at half the CPU and IO weight of
# everything else. Written by Takt's installer; takt uninstall removes it.
[Unit]
Description=Takt's services
Documentation=` + paths.ServiceDocs + `

[Slice]
CPUWeight=50
IOWeight=50
`

// PolkitRule lets Takt's people start, stop and restart Takt's two
// services without a password (a deploy restarts them), and nothing else:
// the people the install names, by user name, so it works in the session
// they are in now, and members of group (from their next login).
func PolkitRule(group string, users []string) string {
	var named, names []string
	for _, u := range users {
		if validName(u) && u != "root" {
			named = append(named, `"`+u+`"`)
			names = append(names, u)
		}
	}
	return fmt.Sprintf(`// Written by Takt's installer (takt uninstall removes it): %[2]s and the
// members of %[1]s may start, stop and restart takt.service and takt-worker.service.
polkit.addRule(function(action, subject) {
    if (action.id == "org.freedesktop.systemd1.manage-units" &&
        ([%[3]s].indexOf(subject.user) >= 0 || subject.isInGroup("%[1]s"))) {
        var unit = action.lookup("unit"), verb = action.lookup("verb");
        if ((unit == "takt.service" || unit == "takt-worker.service") &&
            (verb == "start" || verb == "stop" || verb == "restart")) {
            return polkit.Result.YES;
        }
    }
});
`, group, peopleWords(names), strings.Join(named, ", "))
}

// validName is a user name safe in a JavaScript string and a command line.
func validName(u string) bool {
	if u == "" {
		return false
	}
	for _, r := range u {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func peopleWords(users []string) string {
	if len(users) == 0 {
		return "no one by name"
	}
	return strings.Join(users, ", ")
}

// envOverrides are the TAKT_STATE_DIR and TAKT_CACHE_DIR a per-user unit
// set (Environment=NAME=VALUE lines), so a migration keeps a cache that
// was moved to a bigger disk where it is.
func envOverrides(unit string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		v, ok := strings.CutPrefix(line, "Environment=")
		if !ok {
			continue
		}
		for _, kv := range strings.Fields(strings.Trim(v, `"`)) {
			k, val, ok := strings.Cut(strings.Trim(kv, `"`), "=")
			if ok && (k == "TAKT_STATE_DIR" || k == "TAKT_CACHE_DIR") && filepath.IsAbs(val) {
				out[k] = val
			}
		}
	}
	return out
}
