package install

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

//go:embed SKILL.md
var EmbeddedSkillMarkdown string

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

// InstallSkill writes the embedded SKILL.md to each requested agent's skill directory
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
		if err := os.WriteFile(dst, []byte(EmbeddedSkillMarkdown), 0o644); err != nil {
			return written, err
		}
		written = append(written, dst)
	}
	return written, nil
}
