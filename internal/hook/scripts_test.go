package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Scripts written in the session hid their work: shots.sh running system
// tests, node shot.mjs launching Chromium, a watch loop started with
// nohup setsid. The hook reads them and classifies what they run.
func TestScriptsAreReadForWhatTheyRun(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("shots.sh", "#!/bin/bash\nset -e\nbin/rails test test/system/screenshots_test.rb\n")
	write("watcher", "#!/usr/bin/env bash\nwhile true; do node shot.mjs; sleep 30; done\n")
	write("shot.mjs", "import { chromium } from 'playwright';\nconst b = await chromium.launch();\n")
	write("render.py", "from playwright.sync_api import sync_playwright\nwith sync_playwright() as p:\n    b = p.chromium.launch()\n")
	write("spawn.js", "const { spawn } = require('child_process');\nspawn('chromium', ['--headless']);\n")
	write("lint.sh", "#!/bin/sh\nrubocop app\n")
	write("ci.sh", "#!/bin/sh\ntakt run --name ci -- cargo test\ncargo test\n")
	write("tool.py", "import json\nprint(json.dumps({}))\n")
	write("big.sh", "cargo test\n"+strings.Repeat("# padding\n", maxScriptBytes/10+1))
	b := filepath.Join(dir, "b")

	cases := []struct {
		cmd, kind, what, run string
	}{
		{cmd: "bash shots.sh", kind: kindTest, what: "screenshots_test"},
		{cmd: "./shots.sh", kind: kindTest, what: "screenshots_test"},
		{cmd: "sh -x shots.sh 2>&1 | tail", kind: kindTest, what: "screenshots_test", run: "sh -x shots.sh"},
		{cmd: "nohup setsid ./watcher > w.log 2>&1 &", kind: kindBrowser, what: "shot.mjs", run: "./watcher"},
		{cmd: "node shot.mjs", kind: kindBrowser, what: "shot.mjs"},
		{cmd: "B=" + dir + "; node $B/shot.mjs $B/test", kind: kindBrowser, what: "shot.mjs", run: "node $B/shot.mjs $B/test"},
		{cmd: "python3 render.py", kind: kindBrowser, what: "render.py"},
		{cmd: "node spawn.js", kind: kindBrowser, what: "spawn.js"},
		{cmd: "dbus-run-session -- node shot.mjs", kind: kindBrowser, what: "shot.mjs"},
		// Written from a heredoc earlier on the same line, then run.
		{cmd: "cat > " + b + ".sh <<'EOF'\ncargo build --release\nEOF\nbash " + b + ".sh", kind: kindBuild, what: "cargo build", run: "bash " + b + ".sh"},
		{cmd: "cat <<'EOF' > run.sh\nbin/rails test test/system\nEOF\nchmod +x run.sh && ./run.sh", kind: kindTest, what: "system", run: "./run.sh"},
		{cmd: "tee probe.mjs <<'EOF' >/dev/null\nconst p = require('puppeteer'); await p.launch();\nEOF\nnode probe.mjs", kind: kindBrowser, what: "probe.mjs", run: "node probe.mjs"},
		// Light, unreadable, or already through Takt: let through.
		{cmd: "bash lint.sh"},
		{cmd: "bash ci.sh"},
		{cmd: "python3 tool.py"},
		{cmd: "bash big.sh"},
		{cmd: "bash missing.sh"},
		{cmd: "node -e 'console.log(1)'"},
		{cmd: "cat > notes.sh <<'EOF'\ncargo test\nEOF"},
	}
	for _, c := range cases {
		f := CheckIn(c.cmd, nil, dir)
		switch {
		case c.kind == "" && f != nil:
			t.Errorf("%q: denied as %s", c.cmd, f.Kind)
		case c.kind != "" && f == nil:
			t.Errorf("%q: allowed, want %s", c.cmd, c.kind)
		case f != nil:
			run := c.run
			if run == "" {
				run = c.cmd
			}
			if f.Kind != c.kind || f.What != c.what || f.Run != run {
				t.Errorf("%q: got %s %q run %q, want %s %q run %q", c.cmd, f.Kind, f.What, f.Run, c.kind, c.what, run)
			}
		}
	}

	// A script is read in the line's directory, after its cd.
	if f := CheckIn("cd "+dir+" && bash shots.sh", nil, "/"); f == nil || f.Kind != kindTest {
		t.Errorf("after cd: %+v", f)
	}
	// Over ssh the script is the other machine's: nothing to read here.
	if f := CheckIn("ssh box bash shots.sh", nil, dir); f != nil {
		t.Errorf("a remote script read here: %+v", f)
	}
}

func TestScriptLang(t *testing.T) {
	for file, want := range map[string]string{
		"a.sh": "sh", "a.mjs": "js", "a.py": "py",
		"#!/usr/bin/env -S node --no-warnings\n": "js",
		"#!/usr/bin/python3\n":                   "py",
		"#!/usr/bin/env ruby\n":                  "",
		"plain text\n":                           "",
	} {
		name, body := file, ""
		if strings.HasPrefix(file, "#!") || !strings.Contains(file, ".") {
			name, body = "script", file
		}
		if got := scriptLang(name, body); got != want {
			t.Errorf("%q: %q, want %q", file, got, want)
		}
	}
}
