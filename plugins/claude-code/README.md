# Takt Claude Code Plugin

Bundles the `takt` MCP server (`takt mcp`), the Takt skill (`SKILL.md`), and the hook that sends heavy shell commands to Takt (`takt hook pre-tool`, in `hooks/hooks.json`) in one install.

## Install

```sh
# From the repository checkout:
claude --plugin-dir ./plugins/claude-code

# Or install the skill, the hook and the MCP server directly:
takt skill install --agents claude
claude mcp add takt -- takt mcp
```

Make sure `takt` is installed on your `PATH` (`curl -fsSL https://takt.now/install | sh`).
