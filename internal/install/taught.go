package install

import "path/filepath"

// SkillInstalled says whether Takt's skill is in place for one of the
// coding agents under home, current or from an older Takt: a new session
// of that agent knows Takt. The dashboard's first steps say so only then.
func SkillInstalled(home string) bool {
	for _, a := range codingAgents {
		if a.key == "agents" {
			continue // the shared ~/.agents folder is no agent of its own
		}
		switch skillStatus(filepath.Join(home, a.skill, "SKILL.md")).State {
		case StateCurrent, StateOutdated:
			return true
		}
	}
	return false
}
