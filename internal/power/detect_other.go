//go:build !linux && !darwin

package power

// Detect reports that this OS can't sleep from Takt yet. A Windows worker
// would read Wake-on-LAN from Get-NetAdapterPowerManagement and suspend with
// SetSuspendState (powrprof.dll).
func Detect() *Info {
	return &Info{Reason: "sleeping from Takt isn't supported on this OS yet", Fix: "none yet"}
}
