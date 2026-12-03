package install

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"takt.now/takt/internal/model"
)

// EmbeddedSkillMarkdown is SKILL.md as it is in the repository, the same
// file as the Claude Code plugin's skill. Its metadata version is the
// release it was written for; SkillMarkdown is what Takt installs.
//
//go:embed SKILL.md
var EmbeddedSkillMarkdown string

// SkillMarkdown is the skill this Takt installs: SKILL.md with its
// metadata version set to this build's version, so a person reading it
// and takt skill status can tell which Takt wrote it.
func SkillMarkdown() string { return stampSkillVersion(EmbeddedSkillMarkdown, model.BuildVersion) }

// stampSkillVersion sets the version line in skill's front matter.
func stampSkillVersion(skill, version string) string {
	head, body, ok := splitFrontMatter(skill)
	if !ok {
		return skill
	}
	lines := strings.Split(head, "\n")
	for i, l := range lines {
		if k, _, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && k == "version" && strings.HasPrefix(l, " ") {
			lines[i] = l[:len(l)-len(strings.TrimLeft(l, " "))] + `version: "` + version + `"`
		}
	}
	return "---\n" + strings.Join(lines, "\n") + "---\n" + body
}

// splitFrontMatter splits a skill into its front matter (without the
// --- lines, ending in a newline) and the rest.
func splitFrontMatter(skill string) (head, body string, ok bool) {
	rest, found := strings.CutPrefix(skill, "---\n")
	if !found {
		return "", skill, false
	}
	i := strings.Index(rest, "\n---\n")
	if i < 0 {
		return "", skill, false
	}
	return rest[:i+1], rest[i+5:], true
}

// skillMeta reads a skill's name and metadata version from its front
// matter ("" for one it doesn't have).
func skillMeta(skill string) (name, version string) {
	head, _, ok := splitFrontMatter(strings.ReplaceAll(skill, "\r\n", "\n"))
	if !ok {
		return "", ""
	}
	for _, l := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), ":")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch {
		case k == "name" && !strings.HasPrefix(l, " "):
			name = v
		case k == "version" && strings.HasPrefix(l, " "):
			version = v
		}
	}
	return name, version
}

var allSkillAgents = []string{"agents", "claude", "codex", "cursor", "antigravity"}

// ChosenAgents is the agent keys an --agents value names ("all" or empty:
// every one).
func ChosenAgents(agents []string) []string {
	var out []string
	for _, raw := range agents {
		for _, part := range strings.Split(raw, ",") {
			a := strings.ToLower(strings.TrimSpace(part))
			if a == "all" {
				return allSkillAgents
			}
			if a != "" {
				out = append(out, a)
			}
		}
	}
	if len(out) == 0 {
		return allSkillAgents
	}
	return out
}

// InstallSkill writes the skill (SkillMarkdown) to each requested agent's skill directory
// under homeDir (defaults to os.UserHomeDir). Passing empty or ["all"] installs to all targets.
func InstallSkill(homeDir string, agents []string) ([]string, error) {
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	var chosen []string
	if len(agents) == 0 {
		chosen = allSkillAgents
	} else {
		seen := map[string]bool{}
		for _, raw := range agents {
			for _, part := range strings.Split(raw, ",") {
				a := strings.ToLower(strings.TrimSpace(part))
				if a == "" {
					continue
				}
				if a == "all" {
					for _, k := range allSkillAgents {
						if !seen[k] {
							seen[k] = true
							chosen = append(chosen, k)
						}
					}
					continue
				}
				if _, ok := SkillTargets[a]; !ok {
					return nil, fmt.Errorf("unknown agent %q (use claude, codex, cursor, antigravity, agents, or all)", a)
				}
				if !seen[a] {
					seen[a] = true
					chosen = append(chosen, a)
				}
			}
		}
	}

	var written []string
	for _, agent := range chosen {
		rel := SkillTargets[agent]
		dir := filepath.Join(homeDir, rel)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return written, err
		}
		dst := filepath.Join(dir, "SKILL.md")
		if err := os.WriteFile(dst, []byte(SkillMarkdown()), 0o644); err != nil {
			return written, err
		}
		written = append(written, dst)
	}
	return written, nil
}
