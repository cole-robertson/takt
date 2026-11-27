package install

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	taktssh "takt.now/takt/internal/ssh"
)

const skillMarkdown = `---
name: takt
description: Run heavy builds, tests, and benchmarks through Takt across your machines instead of locally in the agent session.
---

# Takt

Never run heavy builds, full test suites, or benchmarks directly in your session.
Submit them through Takt (via the ` + "`takt`" + ` MCP tools or ` + "`takt run`" + `).

Rules:
- Takt queues work across your machines; it never vetoes a task. A busy machine means wait for your result, never skip verification.
- Declare what the job needs (` + "`cores`" + `, ` + "`mem_mb`" + `, ` + "`features`" + `) and its priority (` + "`ship`" + `, ` + "`check`" + `, ` + "`explore`" + `, ` + "`idle`" + `).
- Give split checks a shared ` + "`group_id`" + ` with ` + "`fail_fast: true`" + `, and repeated branch checks a ` + "`supersede_key`" + ` so stale runs stop early.
`

// Init sets up the SSH key, coordinator service, skill file, and prints reachable SSH hosts.
func Init(binPath string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if binPath == "" {
		binPath = filepath.Join(home, ".local", "bin", "takt")
	}

	// 1. Dedicated SSH key.
	keyPath := taktssh.DefaultKeyPath()
	pub, created, err := taktssh.EnsureKey(keyPath)
	if err != nil {
		return fmt.Errorf("ssh key: %w", err)
	}
	if created {
		fmt.Printf("Created dedicated SSH key: %s\n", keyPath)
	} else {
		fmt.Printf("Using existing SSH key: %s\n", keyPath)
	}
	fmt.Printf("Public key: %s\n", pub)

	// 2. Install coordinator service (systemd on Linux, launchd on macOS).
	switch runtime.GOOS {
	case "linux":
		if err := installSystemd(home, binPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: systemd setup: %v\n", err)
		}
	case "darwin":
		if err := installLaunchd(home, binPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: launchd setup: %v\n", err)
		}
	default:
		fmt.Printf("Service auto-install not yet supported on %s; run `takt serve` manually.\n", runtime.GOOS)
	}

	// 3. Install agent skill.
	skillDir := filepath.Join(home, ".agents", "skills", "takt")
	if err := os.MkdirAll(skillDir, 0o755); err == nil {
		skillPath := filepath.Join(skillDir, "SKILL.md")
		if err := os.WriteFile(skillPath, []byte(skillMarkdown), 0o644); err == nil {
			fmt.Printf("Installed Takt agent skill: %s\n", skillPath)
		}
	}

	// 4. Print MCP config snippet for detected agents.
	fmt.Println("\nAdd Takt MCP server to your coding agents:")
	fmt.Printf("  Claude Code: claude mcp add takt -- %s mcp\n", binPath)
	fmt.Printf("  Codex:       codex mcp add takt -- %s mcp\n", binPath)

	// 5. List SSH hosts from ~/.ssh/config.
	hosts := taktssh.ListSSHConfigHosts()
	if len(hosts) > 0 {
		fmt.Println("\nSSH hosts found in ~/.ssh/config (add any with `takt add <host>`):")
		for _, h := range hosts {
			fmt.Printf("  - %s\n", h)
		}
	}
	return nil
}

func installSystemd(home, binPath string) error {
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		return err
	}
	sliceContent := `[Unit]
Description=Slice for Takt worker jobs

[Slice]
MemoryAccounting=true
CPUAccounting=true
`
	_ = os.WriteFile(filepath.Join(unitDir, "takt-jobs.slice"), []byte(sliceContent), 0o644)

	unit := fmt.Sprintf(`[Unit]
Description=Takt job scheduler coordinator

[Service]
Type=simple
ExecStart=%s serve
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, binPath)
	unitPath := filepath.Join(unitDir, "takt.service")
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote systemd user service: %s\n", unitPath)
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		_ = exec.Command("systemctl", "--user", "enable", "--now", "takt.service").Run()
		fmt.Println("Enabled and started takt.service")
	}
	return nil
}

func installLaunchd(home, binPath string) error {
	dir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>now.takt.coordinator</string>
  <key>ProgramArguments</key><array><string>%s</string><string>serve</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict>
</plist>
`, binPath)
	plistPath := filepath.Join(dir, "now.takt.coordinator.plist")
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote launchd plist: %s\n", plistPath)
	return nil
}
