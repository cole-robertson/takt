package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"takt.now/takt/internal/config"
	"takt.now/takt/internal/container"
)

// takt hook session-start: the coding agents' SessionStart hook (Claude
// Code, Codex). It protects the session as takt protect --self does, and
// gives the agent two lines of context, so every session starts knowing
// what it would otherwise spend a command finding out: whether it is
// protected and the fleet is ready, and whether the project has an image.

// Fleet is how many of the fleet's machines are ready for jobs, and how
// many there are; Asleep are those Takt wakes when work needs them.
type Fleet struct {
	Ready, Asleep, Total int
}

// Session is what the hook reaches outside itself, so tests can stand in
// for it.
type Session struct {
	// Protect moves the agent session into takt-agents.slice. supported is
	// false where Takt has no session protection (macOS, Windows, no
	// systemd); note says why a protection that should work didn't.
	Protect func() (protected, supported bool, note string)
	// Fleet asks the coordinator; an error means it didn't answer.
	Fleet func() (Fleet, error)
}

// SessionStart reads one SessionStart event from r, protects the session,
// and writes the context for the agent to w. Like PreTool it fails open:
// whatever goes wrong, the session starts as usual.
func SessionStart(r io.Reader, w io.Writer, getenv func(string) string, s Session) {
	defer func() { _ = recover() }()
	if getenv("TAKT_JOB_ID") != "" {
		return // a session inside a Takt job is the job's own work
	}
	var in input
	b, _ := io.ReadAll(io.LimitReader(r, 4<<20))
	_ = json.Unmarshal(b, &in)
	text := SessionContext(s, in.Cwd)
	if text == "" {
		return
	}
	_ = json.NewEncoder(w).Encode(output{HookSpecificOutput: hookOutput{HookEventName: "SessionStart", AdditionalContext: text}})
}

// SessionContext is what the session hook tells the agent: one line on
// the session and the fleet, and, in a repository, one on its image.
func SessionContext(s Session, cwd string) string {
	var first []string
	if s.Protect != nil {
		switch protected, supported, note := s.Protect(); {
		case protected:
			first = append(first, "this session is protected: when memory runs short, Takt's jobs stop before it.")
		case supported:
			why := ""
			if note != "" {
				why = " (" + strings.TrimSuffix(note, ".") + ")"
			}
			first = append(first, "this session isn't protected"+why+"; run takt protect --self.")
		}
	}
	if s.Fleet != nil {
		first = append(first, fleetLine(s.Fleet()))
	}
	var lines []string
	if len(first) > 0 {
		for i := 1; i < len(first); i++ {
			first[i] = strings.ToUpper(first[i][:1]) + first[i][1:]
		}
		lines = append(lines, "Takt: "+strings.Join(first, " "))
	}
	if l := imageLine(cwd); l != "" {
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// fleetLine says how many machines are ready for jobs, as a sentence
// that follows "Takt: ".
func fleetLine(f Fleet, err error) string {
	switch {
	case err != nil:
		return "the coordinator isn't answering, so jobs wait until it is back; takt status says why."
	case f.Total == 0:
		return "the fleet has no machine yet, so jobs wait; takt status says why."
	case f.Total == 1 && f.Asleep == 1:
		return "the fleet's one machine is asleep; Takt wakes it when a job needs it."
	case f.Total == 1 && f.Ready == 0:
		return "the fleet's one machine isn't ready, so jobs wait; takt status says why."
	case f.Ready == 0 && f.Asleep == f.Total:
		return fmt.Sprintf("the fleet's %d machines are asleep; Takt wakes one when a job needs it.", f.Total)
	case f.Ready == 0 && f.Asleep > 0:
		return fmt.Sprintf("none of the fleet's %d machines is ready; Takt wakes one of the %d asleep when a job needs it.", f.Total, f.Asleep)
	case f.Ready == 0:
		return fmt.Sprintf("none of the fleet's %d machines is ready, so jobs wait; takt status says why.", f.Total)
	case f.Total == 1:
		return "the fleet's one machine is ready for jobs."
	}
	s := fmt.Sprintf("%d of the fleet's %d machines are ready for jobs", f.Ready, f.Total)
	if f.Asleep > 0 {
		s += fmt.Sprintf(", and %d asleep that Takt wakes when work needs them", f.Asleep)
	}
	return s + "."
}

// imageLine says whether the repository at cwd has an image; "" outside
// a repository.
func imageLine(cwd string) string {
	if cwd == "" {
		return ""
	}
	cfg, root, err := config.FindAndLoad(cwd)
	if root == "" {
		return ""
	}
	project, _, _, _ := projectAt(cwd)
	if err != nil {
		return "Takt: " + project + "'s takt.yml can't be read (" + err.Error() + "); fix it before running jobs."
	}
	image, dockerfile := "", ""
	if cfg != nil {
		image, dockerfile = cfg.Image, cfg.Dockerfile
	}
	spec, err := container.Detect(root, image, dockerfile)
	switch {
	case err != nil:
		return "Takt: " + project + "'s image can't be used (" + err.Error() + "); fix it before running jobs."
	case spec == nil:
		return "Takt: " + project + " has no image: create .devcontainer/ before running jobs, or Takt runs them only on this machine. The takt skill says how."
	}
	return "Takt: " + project + " has an image (" + spec.Source + "), so its jobs run on any machine that fits."
}
