//go:build !windows

package worker

import (
	"strings"
	"testing"

	"takt.now/takt/internal/power"
)

// A fix that installs a package says how on each family a worker runs:
// Arch (pacman), Fedora (dnf) and Debian or Ubuntu (apt). Arch's upgrades
// the system with it: a partial upgrade (-S alone) fails on a mirror that
// has moved on.
func TestInstallFixesCoverEveryDistributionFamily(t *testing.T) {
	for name, fix := range map[string]string{
		"docker":  DockerInstall,
		"buildx":  BuildxMissing().Fix,
		"ethtool": power.EthtoolInstall,
	} {
		for _, pm := range []string{"pacman -Syu --needed", "dnf install", "apt install"} {
			if !strings.Contains(fix, pm) {
				t.Errorf("%s fix lacks %q: %s", name, pm, fix)
			}
		}
	}
}
