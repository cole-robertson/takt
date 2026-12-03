package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// InitProject says how Takt will run the project at repoRoot. Linux jobs run
// in the project's own container, so there is nothing to generate: a project
// with a devcontainer or root Dockerfile needs no config, and one without
// is told, in three short lines, that its jobs stay on this machine and
// how to give it an image.
// detected names what Takt found ("" for nothing).
func InitProject(repoRoot, detected string) string {
	name := filepath.Base(repoRoot)
	if detected != "" {
		return fmt.Sprintf("%s: Linux jobs run in the image from %s; name jobs and their secrets in takt.yml if you like", name, detected)
	}
	return fmt.Sprintf("%s has no image, so its jobs run only on this machine.\n%s", name, AddImageShort)
}

// AddImageShort is how a person gives a project an image, in the words
// takt init uses: an agent does it, or a Dockerfile at the root does.
const AddImageShort = `Ask your agent: "Give this project a devcontainer for Takt."
Or write a Dockerfile at the project's root with its build and test tools.`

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
	if isFile(filepath.Join(repoRoot, "takt.yml")) {
		return false, nil
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "takt.yml"), []byte(stub), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
