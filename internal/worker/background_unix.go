//go:build !windows

package worker

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/systemdrun"
)

// background describes a process the worker starts apart from itself, so
// it outlives the worker: a job's runner, an image push, a Windows image
// build, libvirt.
type background struct {
	unit        string   // the systemd unit's name
	slice       string   // takt.slice, or takt-jobs.slice for work that yields to jobs' rules
	description string   // what systemctl shows
	maxSec      int      // RuntimeMaxSec, or 0 for no limit
	env         []string // NAME=VALUE for it alone
	log         string   // where its output goes without systemd ("" drops it)
}

// startBackground starts argv as b: a transient systemd user unit where
// there is a user manager (its output goes to the journal), else a session
// of its own. It returns the process's pid when it started one itself.
func startBackground(b background, argv ...string) (pid int, err error) {
	if hasSystemdUser() && userBusPath(os.Getenv, os.Getuid()) != "" {
		args := []string{"--user", "--quiet", "--collect", "--unit=" + b.unit, "--slice=" + b.slice, "--description=" + b.description}
		if b.maxSec > 0 {
			args = append(args, fmt.Sprintf("--property=RuntimeMaxSec=%d", b.maxSec))
		}
		// The unit starts from the user manager's environment, not ours:
		// carry Takt's own settings over (a second coordinator's, say).
		env := append(paths.Overrides(), b.env...)
		for _, k := range []string{"HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME"} {
			if v, ok := os.LookupEnv(k); ok {
				env = append(env, k+"="+v)
			}
		}
		for _, kv := range env {
			args = append(args, "--setenv="+kv)
		}
		// Its words reach the program as written: the manager expands "$"
		// in a service's command line unless told not to (systemdrun).
		flags, words := systemdrun.Service(argv)
		args = append(append(append(args, flags...), "--"), words...)
		if out, err := exec.Command("systemd-run", args...).CombinedOutput(); err != nil {
			return 0, fmt.Errorf("systemd-run %s: %w (%s)", b.unit, err, strings.TrimSpace(string(out)))
		}
		return 0, nil
	}
	out, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if b.log != "" {
		out, err = os.OpenFile(b.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	if err != nil {
		return 0, err
	}
	defer out.Close()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = append(os.Environ(), b.env...)
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start %s: %w", b.unit, err)
	}
	pid = cmd.Process.Pid
	return pid, cmd.Process.Release()
}

// detachProcess starts cmd in a session of its own, so it outlives the worker.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
