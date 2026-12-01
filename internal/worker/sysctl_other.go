//go:build !darwin

package worker

import "time"

func sysctlLoadAvg() (l1, l5, l15 float64, ok bool)    { return 0, 0, 0, false }
func sysctlBootTime() (time.Time, bool)                { return time.Time{}, false }
func sysctlMemSize() (int64, bool)                     { return 0, false }
func sysctlSwapMB() (totalMB, usedMB int, ok bool)     { return 0, 0, false }
func appleChip() string                                { return "" }
func sysctlMemPressure() (level, freePct int, ok bool) { return 0, 0, false }
