//go:build !windows

package worker

// Windows' own graphics card list and battery (winprobe_windows.go).

func wmiGPUs() []hostGPU { return nil }

func windowsHasBattery() bool { return false }

func windowsOnBattery() bool { return false }

func windowsGPULive([]hostGPU) {}
