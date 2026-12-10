package systemdrun

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is this machine's systemd version, such as 255 (0 when unknown),
// read once from systemd-run.
var Version = sync.OnceValue(func() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemd-run", "--version").Output()
	if err != nil {
		return 0
	}
	return ParseVersion(string(out))
})

// ParseVersion reads "systemd 262 (262.2-1-arch)" into 262.
func ParseVersion(out string) int {
	f := strings.Fields(out)
	if len(f) < 2 || f[0] != "systemd" {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

// TakesOOMDuration says whether systemd of the given version (0 when
// unknown, taken as new enough) knows a unit's
// ManagedOOMMemoryPressureDurationSec=, added in 257. Before that,
// systemctl set-property refuses the whole call when it is among the
// properties, so the weights and the oomd rule set with it are lost too.
func TakesOOMDuration(version int) bool {
	return version == 0 || version >= 257
}
