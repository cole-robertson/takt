//go:build !windows

package worker

import (
	"context"
	"slices"
	"strings"
)

// removeTaktDocker removes what Takt made in this machine's Docker: its
// job containers (stopped by then), the images it built or pulled from the
// coordinator's registry (labelled takt.repo) and its cache volumes
// (labelled takt.cache). It keeps the base images those builds pulled and
// Docker's build cache, which other projects may share, and says so with the
// commands that remove them. With no Docker here it does nothing.
func removeTaktDocker(ctx context.Context) (notes []string) {
	if _, err := docker(ctx, "version", "--format", "{{.Server.Version}}"); err != nil {
		return nil
	}
	ids := func(args ...string) []string {
		out, err := docker(ctx, args...)
		if err != nil {
			return nil
		}
		var all []string
		for _, id := range strings.Fields(out) {
			if !slices.Contains(all, id) {
				all = append(all, id)
			}
		}
		return all
	}
	for _, step := range []struct {
		what string
		list []string
		rm   []string
	}{
		{"job containers", []string{"ps", "-aq", "--filter", "label=takt.job"}, []string{"rm", "-f"}},
		{"images", []string{"image", "ls", "-q", "--filter", "label=takt.repo"}, []string{"image", "rm", "-f"}},
		{"cache volumes", []string{"volume", "ls", "-q", "--filter", "label=takt.cache"}, []string{"volume", "rm", "-f"}},
	} {
		if list := ids(step.list...); len(list) > 0 {
			if _, err := docker(ctx, append(step.rm, list...)...); err != nil {
				notes = append(notes, "couldn't remove Takt's Docker "+step.what+": "+err.Error())
			}
		}
	}
	return append(notes, "the base images Takt's builds pulled and Docker's build cache stay, as other projects may use them: docker image prune -a and docker builder prune remove what nothing uses")
}
