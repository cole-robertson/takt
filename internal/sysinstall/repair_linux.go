//go:build linux

package sysinstall

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"

	"takt.now/takt/internal/paths"
)

// Repair puts back the root-owned parts of a whole-machine install that a
// program update alone never touches: the sudo rule for --here jobs, the
// polkit rule that lets Takt's people restart its services, and takt.slice.
// The worker's service runs it as root before every start
// (ExecStartPre=+... system repair), so a worker that updated itself to
// its coordinator's build fixes what an older build set up wrong, and
// takt system update repairs the same. It changes a file only when it
// differs from what this build writes, and returns what it couldn't do.
func Repair(sys paths.System) (changed, notes []string) {
	if os.Geteuid() != 0 {
		return nil, []string{ErrNeedAdmin.Error()}
	}
	if want, err := sudoersBody(sys); err == nil && !holdsExactly(sudoersPath, want) {
		if err := writeSudoers(sys); err != nil {
			notes = append(notes, err.Error())
		} else {
			changed = append(changed, sudoersPath)
		}
	}
	if exists(filepath.Dir(filepath.Dir(polkitPath))) && !holdsExactly(polkitPath, []byte(PolkitRule(sys.Account, sys.Users))) {
		if err := writePolkit(sys); err != nil {
			notes = append(notes, err.Error())
		} else {
			changed = append(changed, polkitPath)
		}
	}
	slice := filepath.Join(unitDir, "takt.slice")
	if !holdsExactly(slice, []byte(SystemSlice)) {
		if err := os.WriteFile(slice, []byte(SystemSlice), 0o644); err != nil {
			notes = append(notes, err.Error())
		} else {
			changed = append(changed, slice)
			if err := systemctl("daemon-reload"); err != nil {
				notes = append(notes, err.Error())
			}
		}
	}
	return changed, notes
}

// sudoersBody is the sudo rule this build writes for sys. Only a sudo set
// to require a terminal needs the rule to lift it; sudo-rs rejects the
// setting outright.
func sudoersBody(sys paths.System) ([]byte, error) {
	if _, err := os.Stat("/etc/sudoers.d"); err != nil {
		return nil, err
	}
	sudoV, _ := exec.Command("env", "LC_ALL=C", "sudo", "-V").CombinedOutput()
	return []byte(SudoersRule(sys.Account, sys.Users, sudoRequiresTTY(string(sudoV)))), nil
}

// holdsExactly says whether path holds exactly want.
func holdsExactly(path string, want []byte) bool {
	got, err := os.ReadFile(path)
	return err == nil && bytes.Equal(got, want)
}
