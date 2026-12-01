package install

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"takt.now/takt/internal/protect"
)

// Init sets up the coordinator service and skill files, and says how to join other machines.
func Init(binPath string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if binPath == "" {
		binPath = filepath.Join(home, ".local", "bin", "takt")
	}

	// 1. Install coordinator service (systemd on Linux, launchd on macOS).
	switch runtime.GOOS {
	case "linux":
		if !protect.HasSystemdUser() {
			// A container, or WSL without systemd: nothing would start a
			// unit, so the person runs the coordinator.
			break
		}
		if err := installSystemd(home, binPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: systemd setup: %v\n", err)
		}
	case "darwin":
		if err := installLaunchd(home, binPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: launchd setup: %v\n", err)
		}
	case "windows":
		// takt setup prints the line that registers its Scheduled Task
		// (windows.go): takt.exe registers none itself.
	default:
		fmt.Printf("Takt can't install the coordinator as a service on %s; run `takt serve`.\n", runtime.GOOS)
	}

	// 2. Install embedded agent skill for all coding agents.
	if written, err := InstallSkill(home, []string{"all"}); err == nil {
		for _, p := range written {
			fmt.Printf("Installed Takt agent skill: %s\n", p)
		}
	}

	// 3. Print MCP config snippet for detected agents.
	fmt.Println("\nAdd Takt MCP server to your coding agents:")
	fmt.Printf("  Claude Code: claude mcp add takt -- %s mcp\n", binPath)
	fmt.Printf("  Codex:       codex mcp add takt -- %s mcp\n", binPath)

	fmt.Println("\nJoin your other machines: run `takt join-command` and run the line it prints on each (ssh <host> '<line>' works).")
	return nil
}

func installSystemd(home, binPath string) error {
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		return err
	}
	if res, err := protect.EnsureSlices(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: takt protect slices: %v\n", err)
	} else if res.Message != "" {
		fmt.Println(res.Message)
	}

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
		// Without linger, systemd stops the user's services when their last
		// session ends: on a server reached over ssh, the coordinator would
		// stop at logout and not start again at boot.
		user := os.Getenv("USER")
		if err := exec.Command("loginctl", "enable-linger", user).Run(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: couldn't keep the coordinator running after logout; run: sudo loginctl enable-linger %s\n", user)
		}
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
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/now.takt.coordinator").Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain, plistPath).CombinedOutput(); err != nil {
		// Without a GUI session (over ssh before anyone logged in) it starts
		// at the next login.
		fmt.Fprintf(os.Stderr, "takt: the coordinator starts at the next login on this Mac (%s)\n", strings.TrimSpace(string(out)))
	} else {
		fmt.Println("Started the coordinator (launchd: now.takt.coordinator)")
	}
	return nil
}
