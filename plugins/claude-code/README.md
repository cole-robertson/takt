# Takt Claude Code Plugin

Bundles the `takt` MCP server (`takt mcp`) and the Takt skill (`SKILL.md`) in one install.

## Install

```sh
# From the repository checkout:
claude --plugin-dir ./plugins/claude-code

# Or install the skill and MCP server directly:
takt skill install --agents claude
claude mcp add takt -- takt mcp
```

Make sure `takt` is installed on your `PATH` (`curl -fsSL https://takt.now/install | sh`).
