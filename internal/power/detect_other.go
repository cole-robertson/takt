//go:build !linux && !darwin && !windows

package power

// Detect reports that this OS can't sleep from Takt yet.
func Detect() *Info {
	return &Info{Reason: "sleeping from Takt isn't supported on this OS yet", Fix: "none yet"}
}

// Virtual is "" where Takt can't tell.
func Virtual() string { return "" }
