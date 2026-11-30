//go:build !windows

package worker

import (
	"context"
	"io"
	"time"
)

// runNativeWindowsJob runs a job natively on Windows (winnative_windows.go).
func runNativeWindowsJob(context.Context, ExecRequest, io.Writer) ExecResult {
	return ExecResult{ExitCode: 1, InfraError: "native Windows jobs run only on Windows"}
}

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
