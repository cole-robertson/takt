//go:build !linux && !darwin

package sysinstall

// PowerPlan: setup changes no power settings outside Linux and macOS.
func PowerPlan() string { return "" }
