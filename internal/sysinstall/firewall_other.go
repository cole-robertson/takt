//go:build !linux

package sysinstall

// ActiveFirewall: only Linux's install opens the coordinator's port.
func ActiveFirewall() string { return "" }
