package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/worker"
)

// versionInfo is takt version --json.
type versionInfo struct {
	Version     string            `json:"version"`
	Date        string            `json:"date,omitempty"` // the date of the commit it was built from, YYYY-MM-DD
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	Coordinator *coordinatorBuild `json:"coordinator"`           // null when none answered
	Unreachable string            `json:"unreachable,omitempty"` // why none answered
}

type coordinatorBuild struct {
	Version string `json:"version"`
	Machine string `json:"machine,omitempty"`
}

// runVersion is takt version. Piped, it prints only this takt's version:
// scripts and older workers read it so, to check a build they fetched.
func runVersion(stateDir string, args []string) {
	fs := newFlags("version")
	asJSON := defineJSONFlag(fs)
	parseFlags("version", fs, args)
	noArgs("version", fs.Args())
	if !*asJSON && !stdoutIsTerminal() {
		fmt.Println(model.BuildVersion)
		return
	}
	info := versionInfo{Version: model.BuildVersion, Date: buildDate(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if st, err := coord.NewClient(stateDir).Status(ctx); err == nil {
		info.Coordinator = &coordinatorBuild{Version: st.CoordinatorVersion}
		for _, m := range st.Machines {
			if m.Coordinator {
				info.Coordinator.Machine = m.Name
			}
		}
	} else if errors.Is(err, worker.ErrNotInGroup) {
		info.Unreachable = "this session isn't in Takt's group yet (log out and back in)"
	} else if errors.Is(err, coord.ErrNotJoined) {
		info.Unreachable = "this machine is in no fleet"
	} else {
		info.Unreachable = "no coordinator answered"
	}
	if *asJSON {
		printJSON(info)
		return
	}
	writeVersion(os.Stdout, info)
}

func writeVersion(w io.Writer, info versionInfo) {
	about := info.OS + "/" + info.Arch
	if info.Date != "" {
		about = info.Date + ", " + about
	}
	fmt.Fprintf(w, "takt %s (%s)\n", info.Version, about)
	switch {
	case info.Coordinator == nil:
		fmt.Fprintf(w, "coordinator: %s (takt doctor says more)\n", info.Unreachable)
	case info.Coordinator.Machine != "":
		fmt.Fprintf(w, "coordinator: %s on %s\n", info.Coordinator.Version, info.Coordinator.Machine)
	default:
		fmt.Fprintf(w, "coordinator: %s\n", info.Coordinator.Version)
	}
}

// buildDate is the date of the commit this takt was built from, when the
// build recorded it.
func buildDate() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.time" {
			if t, err := time.Parse(time.RFC3339, s.Value); err == nil {
				return t.Format("2006-01-02")
			}
		}
	}
	return ""
}

// stdoutIsTerminal says whether stdout is a terminal, rather than a pipe
// or a file.
func stdoutIsTerminal() bool {
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
