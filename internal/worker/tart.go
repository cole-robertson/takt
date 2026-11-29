package worker

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A Mac's Linux jobs run in one Linux VM that Tart keeps running beside it.
// The VM joins Takt as a Linux worker of its own (mac-mini-linux), so its
// git mirrors, Docker and caches live inside it and the Mac stays stock.
// The Mac's worker only makes sure the VM exists, runs, has Docker, and has
// joined: `takt worker linux-vm`, which the coordinator runs when the Mac
// connects.

// LinuxVMImage is the Tart image the Linux VM starts from.
var LinuxVMImage = "ghcr.io/cirruslabs/ubuntu:latest"

const linuxVMAgent = "now.takt.linuxvm"

func tartBin() string {
	home, _ := os.UserHomeDir()
	for _, p := range []string{filepath.Join(home, ".local", "bin", "tart"), "/opt/homebrew/bin/tart", "/usr/local/bin/tart"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("tart"); err == nil {
		return p
	}
	return ""
}

func tart(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, tartBin(), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("tart %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(lastLines(string(out), 4)))
	}
	return string(out), nil
}

// vmExec runs a shell command inside the VM through Tart's guest agent.
func vmExec(ctx context.Context, vm, script string) (string, error) {
	return tart(ctx, "exec", vm, "sh", "-c", script)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// runLinuxVM makes sure the Linux VM exists, runs, has Docker and has joined.
func runLinuxVM(args []string) int {
	fs := flag.NewFlagSet("linux-vm", flag.ContinueOnError)
	name := fs.String("name", "", "VM name, also its machine name in Takt")
	cpus := fs.Int("cpus", 6, "CPUs")
	memMB := fs.Int("mem", 8192, "Memory in MB")
	diskGB := fs.Int("disk", 120, "Disk in GB")
	hosts := fs.String("hosts", "", "name=ip lines for the VM's /etc/hosts, comma-separated (mDNS doesn't reach it)")
	join := fs.String("join", "", "Join line to run inside the VM when it hasn't joined yet")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := ensureLinuxVM(*name, *cpus, *memMB, *diskGB, *hosts, *join); err != nil {
		fmt.Fprintln(os.Stderr, "takt worker linux-vm:", err)
		return 1
	}
	return 0
}

func ensureLinuxVM(name string, cpus, memMB, diskGB int, hosts, join string) error {
	if tartBin() == "" {
		return fmt.Errorf("Tart isn't installed; rerun the join line")
	}
	if name == "" {
		return fmt.Errorf("--name is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	list, err := tart(ctx, "list", "--quiet")
	if err != nil {
		return err
	}
	exists := false
	for _, l := range strings.Fields(list) {
		if l == name {
			exists = true
		}
	}
	if !exists {
		fmt.Fprintf(os.Stderr, "takt: creating the Linux VM %s from %s\n", name, LinuxVMImage)
		if _, err := tart(ctx, "clone", LinuxVMImage, name); err != nil {
			return err
		}
		if _, err := tart(ctx, "set", name, "--cpu", fmt.Sprint(cpus), "--memory", fmt.Sprint(memMB), "--disk-size", fmt.Sprint(diskGB)); err != nil {
			return err
		}
	}
	if err := ensureVMAgent(name); err != nil {
		return err
	}
	// Wait for the guest agent.
	deadline := time.Now().Add(4 * time.Minute)
	for {
		ectx, ecancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := vmExec(ectx, name, "true")
		ecancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the VM didn't answer within 4 minutes: %v", err)
		}
		time.Sleep(3 * time.Second)
	}
	if hosts != "" {
		var lines []string
		for _, h := range strings.Split(hosts, ",") {
			if n, ip, ok := strings.Cut(h, "="); ok {
				lines = append(lines, ip+" "+n+" # takt")
			}
		}
		script := "sudo sed -i '/# takt$/d' /etc/hosts && printf '%s\\n' " + shellQuoteAll(lines) + " | sudo tee -a /etc/hosts >/dev/null"
		if _, err := vmExec(ctx, name, script); err != nil {
			return err
		}
	}
	if _, err := vmExec(ctx, name, "command -v docker >/dev/null && docker compose version >/dev/null 2>&1"); err != nil {
		fmt.Fprintf(os.Stderr, "takt: installing Docker in %s\n", name)
		script := `set -e
export DEBIAN_FRONTEND=noninteractive
sudo apt-get update -q
sudo apt-get install -yq docker.io docker-compose-v2 docker-buildx git curl
sudo usermod -aG docker "$(id -un)"
sudo loginctl enable-linger "$(id -un)"
sudo systemctl restart "user@$(id -u)"`
		if out, err := vmExec(ctx, name, script); err != nil {
			return fmt.Errorf("installing Docker: %v %s", err, lastLines(out, 3))
		}
	}
	if join != "" {
		if _, err := vmExec(ctx, name, "test -f ~/.config/takt/worker.json"); err != nil {
			fmt.Fprintf(os.Stderr, "takt: joining %s to Takt\n", name)
			if out, err := vmExec(ctx, name, join); err != nil {
				return fmt.Errorf("joining: %v %s", err, lastLines(out, 3))
			}
		}
	}
	return nil
}

// ensureVMAgent keeps `tart run` going in a LaunchAgent of its own, so the VM
// outlives worker restarts and comes back at login.
func ensureVMAgent(name string) error {
	home, _ := os.UserHomeDir()
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>run</string><string>--no-graphics</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>%s/Library/Logs/takt-linux-vm.log</string>
  <key>StandardErrorPath</key><string>%s/Library/Logs/takt-linux-vm.log</string>
</dict>
</plist>
`, linuxVMAgent, tartBin(), name, home, home)
	path := filepath.Join(home, "Library", "LaunchAgents", linuxVMAgent+".plist")
	old, _ := os.ReadFile(path)
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	loaded := exec.Command("launchctl", "print", domain+"/"+linuxVMAgent).Run() == nil
	if string(old) == plist && loaded {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "bootout", domain+"/"+linuxVMAgent).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain, path).CombinedOutput(); err != nil {
		return fmt.Errorf("starting the VM: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func shellQuoteAll(items []string) string {
	var q []string
	for _, s := range items {
		q = append(q, "'"+strings.ReplaceAll(s, "'", `'\''`)+"'")
	}
	return strings.Join(q, " ")
}
