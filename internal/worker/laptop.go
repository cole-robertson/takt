package worker

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var (
	laptopOnce sync.Once
	laptopIs   bool
)

// isLaptop says whether this machine runs on a battery: a laptop, which
// someone most likely sits at, so its Interactive mode defaults to on. Linux
// shows a laptop's battery as /sys/class/power_supply/BAT*; macOS lists an
// InternalBattery in pmset (Apple Silicon model names like Mac14,2 don't say
// MacBook). The answer doesn't change while the worker runs.
// IsLaptop is isLaptop, for the installer's wizard.
func IsLaptop() bool { return isLaptop() }

func isLaptop() bool {
	laptopOnce.Do(func() {
		switch runtime.GOOS {
		case "linux":
			bats, _ := filepath.Glob("/sys/class/power_supply/BAT*")
			laptopIs = len(bats) > 0
		case "darwin":
			out, err := exec.Command("pmset", "-g", "batt").Output()
			laptopIs = err == nil && pmsetHasBattery(string(out))
		case "windows":
			laptopIs = windowsHasBattery()
		}
	})
	return laptopIs
}

// pmsetHasBattery reads `pmset -g batt`: a MacBook lists
// "-InternalBattery-0 (id=...)"; a Mac mini only "Now drawing from 'AC Power'".
func pmsetHasBattery(out string) bool {
	return strings.Contains(out, "InternalBattery")
}
