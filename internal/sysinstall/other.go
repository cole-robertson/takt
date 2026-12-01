//go:build !linux && !darwin

package sysinstall

import (
	"errors"
	"runtime"

	"takt.now/takt/internal/paths"
)

var errUnsupported = errors.New("takt can't install itself for the whole machine on " + runtime.GOOS + " yet: install for yourself with --user")

// ExitRemoved is the worker's exit status once removed from its coordinator.
const ExitRemoved = 78

func Supported() error { return errUnsupported }

func Install(Options) (paths.System, Result, error) { return paths.System{}, Result{}, errUnsupported }

func StartWorker() error { return errUnsupported }

func Own(paths.System, string) error { return nil }

// GrantPeople: Windows' installer grants the people their access itself.
func GrantPeople(paths.System) []string { return nil }

func AddUser(string) error { return errUnsupported }

func Uninstall(bool, func(string)) error { return errUnsupported }
