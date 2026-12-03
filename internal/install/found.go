package install

// What the installer tells the person before and after it teaches their
// coding agents: which agents it finds, and whether Codex still waits for
// them to trust Takt's hook.

// FoundAgents names the coding agents installed under home, as the
// installer's plan lists them ("Claude Code", "Codex"): the shared
// ~/.agents folder is no agent of its own, so it isn't one of them.
func FoundAgents(home string) []string {
	var names []string
	for _, a := range codingAgents {
		if a.key != "agents" && a.installed(home) {
			names = append(names, a.name)
		}
	}
	return names
}

// CodexHookNeedsTrust says whether Takt's hook is in Codex's hooks.json
// under home but Codex won't run it until the person trusts it (or turns
// it on again) in /hooks.
func CodexHookNeedsTrust(home string) bool {
	switch codexHookTrust(home) {
	case CodexUntrusted, CodexDisabled:
		return true
	}
	return false
}
