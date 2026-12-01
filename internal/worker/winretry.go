package worker

import (
	"time"
)

// RetryWindowsImage forgets the last failure's backoff and gets the image
// now (someone pressed Retry on the coordinator's event).
func RetryWindowsImage() error {
	if !windowsVMsWanted() {
		return nil
	}
	dir := windowsImageDir()
	if winBuildRunning(dir) {
		return nil
	}
	st := readWinBuildState(dir)
	st.Error, st.NextTry, st.Failures = "", time.Time{}, 0
	writeWinBuildState(dir, st)
	maintainWindowsImage()
	return nil
}
