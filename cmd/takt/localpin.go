package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

// localPinWarning says when a job is pinned to this machine although its
// project runs in a container and other machines sit idle, or "" otherwise.
func localPinWarning(project, imageSource string, machines []model.MachineStatus) string {
	if imageSource == "" {
		return ""
	}
	var idle []string
	for _, m := range machines {
		if m.SSHHost == "local" || m.Name == "local" || !m.Online || m.Docker == nil || m.RunningJobs > 0 {
			continue
		}
		idle = append(idle, m.Name)
	}
	if len(idle) == 0 {
		return ""
	}
	return fmt.Sprintf("takt: pinned to this machine by --feature local, but %s runs in its container (%s) and %s %s idle. "+
		"Drop --feature local unless the job needs this checkout's running services (a dev server, the local database, a browser against the local app).",
		project, imageSource, strings.Join(idle, ", "), map[bool]string{true: "is", false: "are"}[len(idle) == 1])
}

// warnLocalPin prints localPinWarning for a job about to be pinned locally.
func warnLocalPin(client *coord.Client, cwd, project string) string {
	root, err := gitship.RepoRoot(cwd)
	if err != nil || root == "" {
		return ""
	}
	image, dockerfile := "", ""
	if cfg, err := config.Load(root + "/takt.toml"); err == nil && cfg != nil {
		if cfg.HasHostSetup() {
			return ""
		}
		image, dockerfile = cfg.Image, cfg.Dockerfile
	}
	spec, err := container.Detect(root, image, dockerfile)
	if err != nil || spec == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := client.Status(ctx)
	if err != nil {
		return ""
	}
	return localPinWarning(project, spec.Source, st.Machines)
}
