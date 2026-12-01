//go:build !windows

package worker

import (
	"fmt"
	"io"
)

// PrepareWindows is a Windows machine's setup (winprep_windows.go).
func PrepareWindows(out io.Writer) bool {
	fmt.Fprintln(out, "takt: this sets up Windows machines only")
	return false
}
