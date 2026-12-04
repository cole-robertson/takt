package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The wizard asked "Teach your coding agents to use Takt?" and then said
// it found none. It asks only when there are agents to teach.
func TestTheWizardAsksToTeachAgentsOnlyWhenItFindsSome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())

	var out strings.Builder
	w := &wizard{out: &out, in: bufio.NewReader(strings.NewReader("n\n"))}
	w.askTeach()
	if strings.Contains(out.String(), "Teach your coding agents") || !w.teach {
		t.Fatalf("no agents here: asked %q, teach %v", out.String(), w.teach)
	}

	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	w = &wizard{out: &out, in: bufio.NewReader(strings.NewReader("n\n"))}
	w.askTeach()
	if !strings.Contains(out.String(), "Teach your coding agents") || w.teach {
		t.Fatalf("Claude Code here: asked %q, teach %v", out.String(), w.teach)
	}

	// --no-agents says no without a question, agents or not.
	out.Reset()
	w = &wizard{out: &out}
	w.answers.agents = "off"
	w.askTeach()
	if out.String() != "" || w.teach {
		t.Fatalf("--no-agents: asked %q, teach %v", out.String(), w.teach)
	}
}
