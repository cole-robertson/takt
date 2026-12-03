package install

import (
	"os"
	"path/filepath"
	"strings"
)

// A repository's own Takt setup (takt init --agents), so teammates and
// cloud agents that clone it learn Takt from it:
//
//   - .claude/skills/takt/SKILL.md, a pointer to the skill of the Takt
//     installed where the agent runs (takt skill print), so the
//     repository never carries a copy that goes stale;
//   - a short Takt section in AGENTS.md, between markers, so takt init
//     can update it and leaves the rest of the file alone.

// ProjectSkillPath is where a repository carries its pointer to Takt's
// skill, relative to its root.
const ProjectSkillPath = ".claude/skills/takt/SKILL.md"

const (
	agentsMDStart = "<!-- takt:start -->"
	agentsMDEnd   = "<!-- takt:end -->"
)

// ProjectSkill is the pointer a repository carries: the skill's name and
// description, and where to read the rest.
func ProjectSkill() string {
	desc := ""
	if head, _, ok := splitFrontMatter(EmbeddedSkillMarkdown); ok {
		for _, l := range strings.Split(head, "\n") {
			if v, ok := strings.CutPrefix(l, "description: "); ok {
				desc = v
			}
		}
	}
	return "---\nname: takt\ndescription: " + desc + "\n---\n\n" +
		"# Work with Takt\n\n" +
		"This repository runs its tests, builds, browsers, servers, renders and evals through [Takt](https://takt.now), on whichever of the team's machines has room, instead of in the agent session.\n\n" +
		"If `takt` is installed (`command -v takt` prints a path), run `takt skill print` and follow the skill it prints before running any of them. It matches the Takt installed here.\n\n" +
		"If it isn't installed, run them as the project's own instructions say.\n"
}

// AgentsMDSection is the Takt section takt init --agents puts in a
// repository's AGENTS.md, markers included. project names its jobs.
func AgentsMDSection(project string) string {
	return agentsMDStart + "\n## Takt\n\n" +
		"Tests, builds, browsers, servers, renders and evals run through [Takt](https://takt.now), on whichever of the team's machines has room: `takt run --name \"" + project + ": <what>\" -- <command>`, never directly in the agent session. Before the first one, run `takt skill print` and follow it. Where `takt` isn't installed, run them as usual.\n" +
		agentsMDEnd + "\n"
}

// SetupProject puts the skill pointer and the AGENTS.md section in the
// repository at root, or updates them; it returns the files it changed. A
// skill at ProjectSkillPath that isn't Takt's stays, with a note.
func SetupProject(root string) (changed, notes []string, err error) {
	skill := filepath.Join(root, filepath.FromSlash(ProjectSkillPath))
	switch b, rerr := os.ReadFile(skill); {
	case rerr == nil && string(b) == ProjectSkill():
	case rerr == nil && skillStatus(skill).State == StateForeign:
		notes = append(notes, ProjectSkillPath+" holds a skill that isn't Takt's, so Takt left it")
	default:
		if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
			return changed, notes, err
		}
		if err := os.WriteFile(skill, []byte(ProjectSkill()), 0o644); err != nil {
			return changed, notes, err
		}
		changed = append(changed, skill)
	}

	md := filepath.Join(root, "AGENTS.md")
	b, rerr := os.ReadFile(md)
	if rerr != nil && !os.IsNotExist(rerr) {
		return changed, notes, rerr
	}
	section := AgentsMDSection(projectName(root))
	text := string(b)
	next := text
	if i, j := agentsMDBounds(text); i >= 0 {
		next = text[:i] + section + text[j:]
	} else {
		switch {
		case text == "":
		case strings.HasSuffix(text, "\n\n"):
		case strings.HasSuffix(text, "\n"):
			next += "\n"
		default:
			next += "\n\n"
		}
		next += section
	}
	if next != text {
		if err := os.WriteFile(md, []byte(next), 0o644); err != nil {
			return changed, notes, err
		}
		changed = append(changed, md)
	}
	return changed, notes, nil
}

// projectName is the repository's name: its folder's, or for a git
// worktree, its main checkout's.
func projectName(root string) string {
	name := filepath.Base(root)
	if b, err := os.ReadFile(filepath.Join(root, ".git")); err == nil {
		if gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			if i := strings.Index(filepath.ToSlash(gitdir), "/.git/"); i > 0 {
				name = filepath.Base(gitdir[:i])
			}
		}
	}
	return name
}

// agentsMDBounds is where Takt's section is in an AGENTS.md: from its
// start marker to after its end marker's line; -1 when it has none.
func agentsMDBounds(text string) (start, end int) {
	i := strings.Index(text, agentsMDStart)
	if i < 0 {
		return -1, -1
	}
	j := strings.Index(text[i:], agentsMDEnd)
	if j < 0 {
		return -1, -1
	}
	end = i + j + len(agentsMDEnd)
	if end < len(text) && text[end] == '\n' {
		end++
	}
	return i, end
}

// CheckProject is the state of the repository's own Takt setup (takt
// init --agents), or nil when it carries none of it.
func CheckProject(root string) *ProjectStatus { return projectStatus(root) }

// projectStatus is the state of the repository's own Takt setup, or nil
// when it carries none of it.
func projectStatus(root string) *ProjectStatus {
	skill := filepath.Join(root, filepath.FromSlash(ProjectSkillPath))
	sk := StatusItem{Kind: "skill", Path: skill}
	switch b, err := os.ReadFile(skill); {
	case os.IsNotExist(err):
		sk.State = StateMissing
	case err != nil:
		sk.State, sk.Detail = StateUnreadable, err.Error()
	case string(b) == ProjectSkill():
		sk.State = StateCurrent
	default:
		if st := skillStatus(skill); st.State == StateForeign {
			sk = st
		} else {
			sk.State, sk.Detail = StateOutdated, "differs from the pointer this Takt writes"
		}
	}

	md := filepath.Join(root, "AGENTS.md")
	sec := StatusItem{Kind: "section", Path: md}
	switch b, err := os.ReadFile(md); {
	case err != nil && !os.IsNotExist(err):
		sec.State, sec.Detail = StateUnreadable, err.Error()
	default:
		text := string(b)
		i, j := agentsMDBounds(text)
		switch {
		case i < 0:
			sec.State = StateMissing
		case text[i:j] == AgentsMDSection(projectName(root)):
			sec.State = StateCurrent
		default:
			sec.State, sec.Detail = StateOutdated, "differs from the section this Takt writes"
		}
	}
	if sk.State == StateMissing && sec.State == StateMissing {
		return nil
	}
	return &ProjectStatus{Root: root, Items: []StatusItem{sk, sec}}
}
