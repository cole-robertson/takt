package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"takt.now/takt/internal/paths"
	"takt.now/takt/internal/selfupdate"
)

// updatePackage is the root side of a packaged worker's update: the worker
// of a whole-machine Linux install runs as Takt's account, so when a package
// manager owns its program it asks for the coordinator's version
// (selfupdate.WriteRequest) and exits, and takt system repair, which its
// service runs as root before it starts again, has the package manager
// install that version here. The worker it starts reads the result
// (selfupdate.ReadResult): the new build, or why there is none.
func updatePackage(sys paths.System, out io.Writer) {
	want, ok := selfupdate.TakeRequest(sys.State)
	if !ok {
		return
	}
	prog := sys.ServiceProgram()
	owner := selfupdate.Detect(prog, selfupdate.System{})
	res := selfupdate.Result{Want: want, At: time.Now().UTC()}
	if owner.Packaged() {
		ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute) // within the unit's TimeoutStartSec
		res = selfupdate.Apply(ctx, owner, programVersion(prog), want, selfupdate.System{})
		cancel()
	} else {
		res.Detail = fmt.Sprintf("no package manager owns %s, so there is no package to update", prog)
	}
	if res.OK {
		fmt.Fprintf(out, "takt: %s for the worker\n", res.Detail)
	} else {
		fmt.Fprintf(out, "takt: the worker asked for takt %s, and it can't be installed: %s\n", want, res.Detail)
	}
	if err := selfupdate.WriteResult(sys.State, res); err != nil {
		fmt.Fprintf(out, "takt: %v\n", err)
	}
}
