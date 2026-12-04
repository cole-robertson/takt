//go:build linux

package sysinstall

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeFirewall replaces the firewall's commands: installed names what is
// on PATH, active whether firewalld runs, answers the output of each
// command line, and calls records what ran.
func fakeFirewall(t *testing.T, installed []string, firewalldActive bool, ufwConfText string, answers map[string]string) *[]string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TAKT_SYSTEM_MARKER", filepath.Join(dir, "etc", "system.json"))
	_ = os.MkdirAll(filepath.Join(dir, "etc"), 0o755)
	conf := filepath.Join(dir, "ufw.conf")
	_ = os.WriteFile(conf, []byte(ufwConfText), 0o644)
	oldRun, oldLook, oldConf := firewallRun, firewallLook, ufwConf
	t.Cleanup(func() { firewallRun, firewallLook, ufwConf = oldRun, oldLook, oldConf })
	ufwConf = conf
	var calls []string
	firewallLook = func(name string) bool { return slices.Contains(installed, name) }
	firewallRun = func(name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		calls = append(calls, line)
		if name == "systemctl" {
			if firewalldActive {
				return "", nil
			}
			return "", errors.New("inactive")
		}
		out, ok := answers[line]
		if !ok {
			return "", nil
		}
		if strings.HasPrefix(out, "ERR:") {
			return strings.TrimPrefix(out, "ERR:"), errors.New("exit status 1")
		}
		return out, nil
	}
	return &calls
}

func TestActiveFirewall(t *testing.T) {
	fakeFirewall(t, nil, true, "ENABLED=yes\n", nil)
	if fw := ActiveFirewall(); fw != "" {
		t.Errorf("nothing installed, yet %q", fw)
	}
	fakeFirewall(t, []string{"firewall-cmd"}, true, "", nil)
	if fw := ActiveFirewall(); fw != "firewalld" {
		t.Errorf("firewalld running: %q", fw)
	}
	fakeFirewall(t, []string{"firewall-cmd", "ufw"}, false, "# comment\nENABLED=no\n", nil)
	if fw := ActiveFirewall(); fw != "" {
		t.Errorf("both off: %q", fw)
	}
	fakeFirewall(t, []string{"ufw"}, false, "# comment\nENABLED=yes\nLOGLEVEL=low\n", nil)
	if fw := ActiveFirewall(); fw != "ufw" {
		t.Errorf("ufw on: %q", fw)
	}
}

// firewalld: the port opens now and from boot, and the uninstall closes
// it; one the person opened themselves stays theirs.
func TestCoordinatorPortFirewalld(t *testing.T) {
	calls := fakeFirewall(t, []string{"firewall-cmd"}, true, "", map[string]string{"firewall-cmd --permanent --query-port=7743/tcp": "no"})
	note, err := openCoordinatorPort()
	if err != nil || !strings.Contains(note, "opened TCP 7743 in firewalld") {
		t.Fatalf("note %q, err %v", note, err)
	}
	for _, want := range []string{"firewall-cmd --permanent --add-port=7743/tcp", "firewall-cmd --add-port=7743/tcp"} {
		if !slices.Contains(*calls, want) {
			t.Errorf("didn't run %q: %q", want, *calls)
		}
	}
	*calls = nil
	var said []string
	closeCoordinatorPort(func(s string) { said = append(said, s) })
	if !slices.Contains(*calls, "firewall-cmd --permanent --remove-port=7743/tcp") || !slices.Contains(*calls, "firewall-cmd --remove-port=7743/tcp") || len(said) != 1 || !strings.Contains(said[0], "closed TCP 7743") {
		t.Errorf("close ran %q, said %q", *calls, said)
	}
	// Closed once: a second uninstall touches nothing.
	*calls = nil
	closeCoordinatorPort(func(string) {})
	if len(*calls) != 0 {
		t.Errorf("closed again: %q", *calls)
	}

	calls = fakeFirewall(t, []string{"firewall-cmd"}, true, "", map[string]string{"firewall-cmd --permanent --query-port=7743/tcp": "yes"})
	if note, err := openCoordinatorPort(); note != "" || err != nil {
		t.Errorf("open already: note %q, err %v", note, err)
	}
	closeCoordinatorPort(func(string) {})
	for _, c := range *calls {
		if strings.Contains(c, "add-port") || strings.Contains(c, "remove-port") {
			t.Errorf("touched the person's own rule: %q", *calls)
		}
	}
}

func TestCoordinatorPortUfw(t *testing.T) {
	calls := fakeFirewall(t, []string{"ufw"}, false, "ENABLED=yes\n", map[string]string{"ufw allow 7743/tcp comment Takt coordinator": "Rule added\nRule added (v6)"})
	note, err := openCoordinatorPort()
	if err != nil || !strings.Contains(note, "opened TCP 7743 in ufw") {
		t.Fatalf("note %q, err %v", note, err)
	}
	*calls = nil
	closeCoordinatorPort(func(string) {})
	if !slices.Equal(*calls, []string{"ufw delete allow 7743/tcp"}) {
		t.Errorf("close ran %q", *calls)
	}

	// A rule the person had: ufw skips it, and the uninstall leaves it.
	calls = fakeFirewall(t, []string{"ufw"}, false, "ENABLED=yes\n", map[string]string{"ufw allow 7743/tcp comment Takt coordinator": "Skipping adding existing rule\nSkipping adding existing rule (v6)"})
	if note, err := openCoordinatorPort(); note != "" || err != nil {
		t.Errorf("open already: note %q, err %v", note, err)
	}
	*calls = nil
	closeCoordinatorPort(func(string) {})
	if len(*calls) != 0 {
		t.Errorf("deleted the person's own rule: %q", *calls)
	}

	// A failure says what to run.
	fakeFirewall(t, []string{"ufw"}, false, "ENABLED=yes\n", map[string]string{"ufw allow 7743/tcp comment Takt coordinator": "ERR:ERROR: problem running iptables"})
	if _, err := openCoordinatorPort(); err == nil || !strings.Contains(err.Error(), "sudo ufw allow 7743/tcp") {
		t.Errorf("err %v", err)
	}
}

// No firewall Takt knows is on: nothing runs.
func TestCoordinatorPortNoFirewall(t *testing.T) {
	calls := fakeFirewall(t, []string{"ufw"}, false, "ENABLED=no\n", nil)
	if note, err := openCoordinatorPort(); note != "" || err != nil {
		t.Errorf("note %q, err %v", note, err)
	}
	for _, c := range *calls {
		if strings.HasPrefix(c, "ufw") || strings.HasPrefix(c, "firewall-cmd") {
			t.Errorf("ran %q", c)
		}
	}
}
