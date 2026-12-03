package config

import (
	"strings"
	"testing"
)

// takt init in a project without an image says so in three short lines:
// what it means, and the two ways to fix it.
func TestInitProjectWithoutImage(t *testing.T) {
	got := InitProject("/src/webapp", "")
	want := "webapp has no image, so its jobs run only on this machine.\n" +
		"Ask your agent: \"Give this project a devcontainer for Takt.\"\n" +
		"Or write a Dockerfile at the project's root with its build and test tools."
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Count(got, "\n") != 2 {
		t.Errorf("not three lines:\n%s", got)
	}
	if got := InitProject("/src/webapp", ".devcontainer/devcontainer.json"); !strings.Contains(got, "image from .devcontainer/devcontainer.json") {
		t.Errorf("with an image: %s", got)
	}
}
