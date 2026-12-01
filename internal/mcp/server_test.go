package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveJobFromTaktYML(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	yml := "jobs:\n  test: { run: go test ./..., priority: P2 }\n"
	if err := os.WriteFile(filepath.Join(dir, "takt.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}

	in := SubmitInput{Job: "test", WorkDir: dir}
	j, _, err := resolveJob(&in)
	if err != nil || j == nil || j.Run != "go test ./..." || in.Priority != "P2" {
		t.Fatalf("job %+v priority %q err %v", j, in.Priority, err)
	}
	in = SubmitInput{Job: "test", WorkDir: dir, Priority: "P0"}
	if _, _, err := resolveJob(&in); err != nil || in.Priority != "P0" {
		t.Fatalf("a given priority wins: %q %v", in.Priority, err)
	}
	if j, _, err := resolveJob(&SubmitInput{Command: "make", WorkDir: dir}); j != nil || err != nil {
		t.Fatalf("a command is a command: %+v %v", j, err)
	}

	for in, want := range map[*SubmitInput]string{
		{Job: "lint", WorkDir: dir}:                  `no job "lint" in takt.yml (jobs: test)`,
		{Job: "test", Command: "make", WorkDir: dir}: "give command or job, not both",
		{WorkDir: dir}:                               "give a command, or job",
		{Job: "test", WorkDir: t.TempDir()}:          "has no takt.yml with jobs",
	} {
		if _, _, err := resolveJob(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", *in, err, want)
		}
	}
}
