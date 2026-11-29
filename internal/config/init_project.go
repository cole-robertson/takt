package config

import (
	"fmt"
	"path/filepath"
)

// InitProject says how Takt will run the project at repoRoot. Linux jobs run
// in the project's own container, so there is nothing to generate: a project
// with a devcontainer or root Dockerfile needs no takt.toml, and one without
// gets told to add a Dockerfile (the tools only) rather than host setup.
// detected names what Takt found ("" for nothing).
func InitProject(repoRoot, detected string) string {
	name := filepath.Base(repoRoot)
	if detected != "" {
		return fmt.Sprintf("%s: Linux jobs run in the image from %s; no takt.toml needed (add [secrets] there if jobs need any)", name, detected)
	}
	return fmt.Sprintf("%s: no Dockerfile or .devcontainer, so jobs run on a machine's host and need its tools.\nAdd a root Dockerfile with the tools only (the checkout is mounted at run time) and Linux jobs run in it on any machine.", name)
}
