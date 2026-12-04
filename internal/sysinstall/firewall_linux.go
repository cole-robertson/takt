//go:build linux

package sysinstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/paths"
)

// The coordinator's port. Workers dial out to it, so it is the only one
// another machine must reach, and only on the coordinator's machine. When
// firewalld or ufw is on there, the install opens it (and only it), and
// the uninstall closes it again if the install was what opened it.

// firewallRun runs a firewall's command and returns its output; tests
// replace it.
var firewallRun = func(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// firewallLook says whether a program is installed; tests replace it. The
// plan asks before sudo, whose PATH may lack the sbin folders ufw is in.
var firewallLook = func(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for _, d := range []string{"/usr/sbin", "/sbin"} {
		if st, err := os.Stat(filepath.Join(d, name)); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

// ufwConf is ufw's settings file, which says whether it is on.
var ufwConf = "/etc/ufw/ufw.conf"

// ActiveFirewall is the firewall that is on here: "firewalld", "ufw", or
// "" for none Takt knows. It needs no administrator, so the plan shown
// before sudo can name it.
func ActiveFirewall() string {
	if firewallLook("firewall-cmd") {
		if _, err := firewallRun("systemctl", "is-active", "--quiet", "firewalld.service"); err == nil {
			return "firewalld"
		}
	}
	if firewallLook("ufw") {
		if b, err := os.ReadFile(ufwConf); err == nil && ufwEnabled(string(b)) {
			return "ufw"
		}
	}
	return ""
}

// ufwEnabled reads ufw.conf's ENABLED=yes.
func ufwEnabled(conf string) bool {
	for _, l := range strings.Split(conf, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if ok && strings.TrimSpace(k) == "ENABLED" {
			return strings.Trim(strings.TrimSpace(v), `"'`) == "yes"
		}
	}
	return false
}

// firewallMarker records which firewall the install opened the port in,
// so the uninstall closes only what Takt opened.
func firewallMarker() string { return filepath.Join(filepath.Dir(paths.SystemMarker()), "firewall") }

// openCoordinatorPort opens the coordinator's port in the active firewall,
// once, and says what it did ("" when there was nothing to do).
func openCoordinatorPort() (string, error) {
	port := fmt.Sprintf("%d/tcp", CoordinatorPort)
	switch fw := ActiveFirewall(); fw {
	case "firewalld":
		// Its default zone, now and from the next boot. A port open there
		// already (the person's own rule) stays theirs.
		if out, _ := firewallRun("firewall-cmd", "--permanent", "--query-port="+port); out == "yes" {
			return "", nil
		}
		if out, err := firewallRun("firewall-cmd", "--permanent", "--add-port="+port); err != nil {
			return "", fmt.Errorf("couldn't open TCP %d in firewalld, so other machines can't reach this coordinator: %s (run: sudo firewall-cmd --permanent --add-port=%s && sudo firewall-cmd --reload)", CoordinatorPort, out, port)
		}
		if out, err := firewallRun("firewall-cmd", "--add-port="+port); err != nil {
			return "", fmt.Errorf("couldn't open TCP %d in firewalld until the next boot: %s (run: sudo firewall-cmd --reload)", CoordinatorPort, out)
		}
		_ = os.WriteFile(firewallMarker(), []byte(fw+"\n"), 0o644)
		return fmt.Sprintf("opened TCP %d in firewalld, so other machines reach the coordinator", CoordinatorPort), nil
	case "ufw":
		out, err := firewallRun("ufw", "allow", port, "comment", "Takt coordinator")
		if err != nil {
			return "", fmt.Errorf("couldn't open TCP %d in ufw, so other machines can't reach this coordinator: %s (run: sudo ufw allow %s)", CoordinatorPort, out, port)
		}
		if strings.Contains(out, "Skipping") { // the person's own rule, there already
			return "", nil
		}
		_ = os.WriteFile(firewallMarker(), []byte(fw+"\n"), 0o644)
		return fmt.Sprintf("opened TCP %d in ufw, so other machines reach the coordinator", CoordinatorPort), nil
	}
	return "", nil
}

// closeCoordinatorPort closes the port the install opened, if it did.
func closeCoordinatorPort(out func(string)) {
	b, err := os.ReadFile(firewallMarker())
	if err != nil {
		return
	}
	port := fmt.Sprintf("%d/tcp", CoordinatorPort)
	switch fw := strings.TrimSpace(string(b)); fw {
	case "firewalld":
		_, err1 := firewallRun("firewall-cmd", "--permanent", "--remove-port="+port)
		_, _ = firewallRun("firewall-cmd", "--remove-port="+port)
		if err1 != nil {
			out(fmt.Sprintf("couldn't close TCP %d in firewalld: sudo firewall-cmd --permanent --remove-port=%s", CoordinatorPort, port))
		} else {
			out(fmt.Sprintf("closed TCP %d in firewalld", CoordinatorPort))
		}
	case "ufw":
		if _, err := firewallRun("ufw", "delete", "allow", port); err != nil {
			out(fmt.Sprintf("couldn't close TCP %d in ufw: sudo ufw delete allow %s", CoordinatorPort, port))
		} else {
			out(fmt.Sprintf("closed TCP %d in ufw", CoordinatorPort))
		}
	}
	_ = os.Remove(firewallMarker())
}
