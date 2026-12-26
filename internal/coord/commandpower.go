package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type powerCommands struct {
	Wake  string `json:"wake"`
	Sleep string `json:"sleep"`
}
type powerAdminKey struct{}

// A system socket can be shared with job submitters. Only the service
// account or root may configure commands executed as the coordinator.
func powerPeer(ctx context.Context, conn net.Conn) context.Context {
	uid, ok := peerUID(conn)
	return context.WithValue(ctx, powerAdminKey{}, ok && (uid == 0 || uid == os.Getuid()))
}

func (c *Client) SetPowerCommands(ctx context.Context, name, wake, sleep string) error {
	return c.doJSON(ctx, "POST", "/machines/"+url.PathEscape(name)+"/power-commands", powerCommands{wake, sleep}, nil)
}

func (c *Coordinator) configurePower(w http.ResponseWriter, r *http.Request) {
	if allowed, ok := r.Context().Value(powerAdminKey{}).(bool); ok && !allowed {
		http.Error(w, "configure power commands as the coordinator service account or root", http.StatusForbidden)
		return
	}
	var pair powerCommands
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&pair); err != nil {
		http.Error(w, "invalid power commands", 400)
		return
	}
	name := r.PathValue("name")
	err := c.setPowerCommands(name, pair)
	writeJSON(w, map[string]bool{"ok": err == nil}, err)
}

func (c *Coordinator) setPowerCommands(name string, p powerCommands) error {
	p.Wake = strings.TrimSpace(p.Wake)
	p.Sleep = strings.TrimSpace(p.Sleep)
	if (p.Wake == "") != (p.Sleep == "") || strings.ContainsRune(p.Wake+p.Sleep, 0) {
		return errors.New("set both --wake-command and --sleep-command, or clear both")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	if !ok || m.Coordinator || m.EphemeralJob != "" {
		return fmt.Errorf("choose a joined worker for power commands")
	}
	if c.powerBusy[name] {
		return errors.New("a power command is running")
	}
	if err := c.store.SetPowerCommands(name, p.Wake, p.Sleep); err != nil {
		return err
	}
	delete(c.wakeSince, name)
	delete(c.wokeAt, name)
	c.triggerTick()
	return nil
}

func (c *Coordinator) reservePower(name string) error {
	c.mu.Lock()
	if c.powerBusy[name] {
		c.mu.Unlock()
		return fmt.Errorf("a power command for %s is already running", name)
	}
	if c.powerBusy == nil {
		c.powerBusy = map[string]bool{}
	}
	c.powerBusy[name] = true
	c.mu.Unlock()
	return nil
}
func (c *Coordinator) releasePower(name string) {
	c.mu.Lock()
	delete(c.powerBusy, name)
	c.mu.Unlock()
}

// Run only the locally configured command, with no interpolation of
// machine names, job data or other worker-controlled input.
func (c *Coordinator) commandPower(ctx context.Context, name string, wake bool) error {
	up, down, err := c.store.PowerCommands(name)
	if err != nil {
		return errors.New("power commands are unavailable")
	}
	action, cmd := "sleep", down
	if wake {
		action, cmd = "wake", up
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var run *exec.Cmd
	if runtime.GOOS == "windows" {
		run = exec.CommandContext(ctx, "cmd.exe", "/d", "/s", "/c", cmd)
	} else {
		run = exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	}
	run.Env = append(os.Environ(), "TAKT_MACHINE="+name)
	// Provider output can include credentials. Never forward it to a job or log.
	if err := run.Run(); err != nil {
		reason := "could not start"
		if ctx.Err() != nil {
			reason = ctx.Err().Error()
		} else if run.ProcessState != nil {
			reason = run.ProcessState.String()
		}
		msg := fmt.Sprintf("%s command failed for %s (%s)", action, name, reason)
		_, _ = c.addEvent(name, WorkerEvent{Kind: "sleep", Text: msg})
		return errors.New(msg)
	}
	return nil
}
