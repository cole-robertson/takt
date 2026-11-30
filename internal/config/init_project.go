package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// InitProject says how Takt will run the project at repoRoot. Linux jobs run
// in the project's own container, so there is nothing to generate: a project
// with a devcontainer or root Dockerfile needs no config, and one without
// gets told to add a Dockerfile (the tools only).
// detected names what Takt found ("" for nothing).
func InitProject(repoRoot, detected string) string {
	name := filepath.Base(repoRoot)
	if detected != "" {
		return fmt.Sprintf("%s: Linux jobs run in the image from %s; name jobs and their secrets in takt.yml if you like", name, detected)
	}
	return fmt.Sprintf("%s: no Dockerfile or .devcontainer, so jobs run here (--here), in this checkout.\nAdd a root Dockerfile with the tools only (the checkout is mounted at run time) and Linux jobs run in it on any machine.", name)
}

// stub is the takt.yml `takt init` writes: everything optional, commented.
const stub = `# Takt: https://takt.now/takt-yml/
# Everything here is optional. Jobs run in the project's .devcontainer or
# Dockerfile, sized from history, wherever there is room.

# image: .devcontainer          # or a Dockerfile path, or an image like ruby:3.4
# secrets:
#   RAILS_MASTER_KEY: { from_file: config/master.key }
#   OPENAI_API_KEY: $(pass show openai/api-key)  # any command that prints it

jobs:
  # takt run test
  # test: { run: bin/rails test, mem: 6G }
`

// WriteStub writes a commented takt.yml at repoRoot when the project has
// none, and says whether it did.
func WriteStub(repoRoot string) (bool, error) {
	for _, n := range yamlNames {
		if isFile(filepath.Join(repoRoot, n)) {
			return false, nil
		}
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "takt.yml"), []byte(stub), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
