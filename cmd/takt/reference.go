package main

import (
	"fmt"
	"io"
	"strings"
)

// The CLI reference in the docs (docs/_reference/cli.md) is takt help
// --reference: the same text as each command's help, so the two can't
// drift. TestCLIReferenceIsCurrent fails when the file is out of date.

const referenceFrontMatter = `---
layout: default
title: CLI
nav_order: 1
redirect_from:
  - /cli-and-mcp/
description: Every takt command as its help prints it, the codes takt exits with, and where Takt keeps its files.
---

<!-- Generated from cmd/takt/commands.go by: go run ./cmd/takt help --reference > docs/_reference/cli.md -->
`

const referenceIntro = `The CLI works on every machine in the fleet. On the coordinator's machine it talks to the coordinator over its local socket. Elsewhere it reaches the coordinator over TLS, with the machine's worker token.

` + "`takt help COMMAND`" + ` and ` + "`takt COMMAND --help`" + ` print what this page says about a command. ` + "`-v`" + ` makes any command say more, the coordinator's own error details included.

When the coordinator runs another version of Takt than this ` + "`takt`" + `, during an update, ` + "`takt`" + ` says so on stderr: once per process, and once a day per agent session.`

const referenceFiles = `| | State | Cache (rebuildable) |
| :--- | :--- | :--- |
| Linux | ` + "`~/.local/state/takt`" + ` | ` + "`~/.cache/takt`" + ` |
| macOS | ` + "`~/Library/Application Support/takt`" + ` | ` + "`~/Library/Caches/takt`" + ` |
| Windows | ` + "`%LOCALAPPDATA%\\takt\\state`" + ` | ` + "`%LOCALAPPDATA%\\takt\\cache`" + ` |

The state holds ` + "`takt.db`" + ` (SQLite), job logs, the socket and the worker's key. The cache holds the image registry, build caches, job checkouts and VM images. ` + "`TAKT_STATE_DIR`" + ` and ` + "`TAKT_CACHE_DIR`" + ` move them. On Linux, set them in ` + "`~/.config/environment.d/takt.conf`" + `.`

// inReference says whether c belongs in the CLI reference: the commands
// takt help lists, and those under them.
func inReference(c *command) bool {
	top, _, _ := strings.Cut(c.name, " ")
	parent, _ := lookupCommand([]string{top})
	return parent != nil && parent.group != ""
}

func writeReference(w io.Writer) {
	fmt.Fprint(w, referenceFrontMatter)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "# CLI")
	fmt.Fprintln(w)
	fmt.Fprintln(w, referenceIntro)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "```text")
	writeTopHelp(w, false)
	fmt.Fprintln(w, "```")
	for _, g := range commandGroups {
		fmt.Fprintf(w, "\n## %s\n", g)
		for _, c := range commands {
			if !inReference(c) {
				continue
			}
			top, _ := lookupCommand([]string{strings.Fields(c.name)[0]})
			if top.group != g {
				continue
			}
			fmt.Fprintf(w, "\n### takt %s\n\n", c.name)
			fmt.Fprintln(w, c.about)
			if c.details != "" {
				for _, p := range strings.Split(c.details, "\n\n") {
					fmt.Fprintln(w)
					fmt.Fprintln(w, p)
				}
			}
			fmt.Fprintln(w)
			fmt.Fprintln(w, "```text")
			fmt.Fprint(w, strings.TrimPrefix(helpBody(c), "\n"))
			fmt.Fprintln(w, "```")
		}
	}
	fmt.Fprintln(w, "\n## Exit codes")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "```text")
	fmt.Fprint(w, exitCodesText)
	fmt.Fprintln(w, "```")
	fmt.Fprintln(w, "\n## Files")
	fmt.Fprintln(w)
	fmt.Fprintln(w, referenceFiles)
}
