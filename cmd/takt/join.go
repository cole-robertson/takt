package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
)

// takt join <host>: join another machine over SSH, from a machine in the
// fleet. The person running it is the fleet's operator, so the join needs
// no approval: it mints a one-time token as takt join-command does, never
// prints it, and runs the one-line installer on the host through the
// person's own ssh (their config, keys and agent). SSH stays optional:
// takt join-command prints the line for people without it.

// sshRunner runs commands on a host through ssh.
type sshRunner struct {
	bin  string // ssh, or TAKT_SSH (tests use a fake)
	host string
	tty  bool // ssh -t, for a sudo or a host key prompt on the way

	noAgents bool // the install skips the coding agents there
	perUser  bool // the install is for the login alone, not the whole machine
	whole    bool // a Mac's install for the whole machine (Linux container jobs only), not its default per user

	tunnel     bool // join through a reverse SSH tunnel from the coordinator
	tunnelPort int
}

// output runs cmd on the host and returns what it printed.
func (r sshRunner) output(ctx context.Context, cmd string) (string, error) {
	c := exec.CommandContext(ctx, r.bin, r.host, cmd)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), errors.New(firstLineOf(msg))
	}
	return out.String(), nil
}

// stream runs cmd on the host with its output on out.
func (r sshRunner) stream(ctx context.Context, cmd string, out io.Writer) error {
	args := []string{r.host, cmd}
	if r.tty {
		args = append([]string{"-t"}, args...)
	}
	c := exec.CommandContext(ctx, r.bin, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, out, out
	return c.Run()
}

func stdinIsTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// remoteOS says what the host runs: "unix" (Linux, macOS) or "windows"
// (OpenSSH on Windows, whose shell is cmd or PowerShell; Git Bash's uname
// says MINGW, and the PowerShell line sets Windows up fully).
func remoteOS(ctx context.Context, r sshRunner) (string, error) {
	out, err := r.output(ctx, "uname -s")
	if err == nil {
		switch s := strings.TrimSpace(out); {
		case strings.HasPrefix(s, "Linux"), strings.HasPrefix(s, "Darwin"):
			return "unix", nil
		case strings.HasPrefix(s, "MINGW"), strings.HasPrefix(s, "MSYS"), strings.HasPrefix(s, "CYGWIN"):
			return "windows", nil
		}
	}
	if out, werr := r.output(ctx, "powershell -NoProfile -Command $PSVersionTable.PSVersion.Major"); werr == nil && strings.TrimSpace(out) != "" {
		return "windows", nil
	}
	if err != nil {
		return "", fmt.Errorf("can't run commands on %s over ssh: %v", r.host, err)
	}
	return "", fmt.Errorf("%s runs %s, which Takt doesn't join", r.host, strings.TrimSpace(out))
}

var (
	lineBase = regexp.MustCompile(`(https://[^\s']+)/install`)
	linePin  = regexp.MustCompile(`--pinnedpubkey '([^']+)'`)
)

// joinPlan is what runs on the host: the check that it reaches the
// coordinator, and the install.
type joinPlan struct {
	base, check, install string
}

// planJoin makes the commands for a host of kind osKind from the join
// lines (the token is only in install).
func planJoin(osKind string, lines coord.JoinLines, name string, noAgents, perUser, wholeMachine bool) (joinPlan, error) {
	m := lineBase.FindStringSubmatch(lines.Sh)
	if m == nil {
		return joinPlan{}, errors.New("the coordinator's join line has no address in it")
	}
	p := joinPlan{base: m[1]}
	switch osKind {
	case "windows":
		if lines.PowerShell == "" {
			return joinPlan{}, errors.New("this coordinator has no Windows join line yet (update it)")
		}
		p.check = "curl.exe -fsSk --max-time 10 " + p.base + "/version"
		extra := ""
		if noAgents {
			extra += " -NoAgents"
		}
		if perUser {
			extra += " -User"
		}
		p.install = `powershell -NoProfile -ExecutionPolicy Bypass -Command "` + lines.PowerShell + ` -Name ` + name + extra + `"`
	default:
		pin := ""
		if pm := linePin.FindStringSubmatch(lines.Sh); pm != nil {
			pin = "--pinnedpubkey '" + pm[1] + "' "
		}
		p.check = "curl -fsSk --max-time 10 " + pin + p.base + "/version"
		p.install = lines.Sh + " --name " + name
		if noAgents {
			p.install += " --no-agents"
		}
		if perUser {
			p.install += " --user"
		}
		if wholeMachine {
			p.install += " --whole-machine"
		}
	}
	return p, nil
}

// hostShortName is a machine name for host: no user, no domain.
func hostShortName(host string) string {
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if i := strings.IndexByte(host, '.'); i > 0 && net.ParseIP(strings.Trim(host, "[]")) == nil {
		host = host[:i]
	}
	return cleanName(host)
}

// unreachableHint says what to do when host can't reach the coordinator at
// base.
func unreachableHint(host, base string, err error) error {
	addr := base
	if u, perr := url.Parse(base); perr == nil {
		addr = u.Hostname()
	}
	return fmt.Errorf("%s can't reach %s (%v): join it with --tunnel (an SSH tunnel this coordinator keeps open), or give it a way in: a tailnet (Tailscale) and --host <tailnet name>, or --host <public address>", host, addr, err)
}

func runJoinHost(stateDir string, args []string) {
	const usage = "usage: takt join <host> [--name <name>] [--not-used] [--host <address>] [--tunnel [--tunnel-port <port>]] [--user] [--no-agents]"
	fs := flag.NewFlagSet("join", flag.ExitOnError)
	name := fs.String("name", "", "The machine's name in the fleet (default: the host's short name)")
	notUsed := fs.Bool("not-used", false, "Join it with Run jobs here off: Takt sends it no fleet job until you turn it on")
	host := fs.String("host", "", "The coordinator address the host dials (a tailnet name, or a public or tunnel address)")
	noAgents := fs.Bool("no-agents", false, "Don't install Takt's skill and MCP server for the coding agents there")
	perUser := fs.Bool("user", false, "Install Takt there for your login alone (no administrator), instead of for the whole machine")
	whole := fs.Bool("whole-machine", false, "On a Mac: install for the whole machine, from boot, for Linux container jobs only (a Mac installs per user by default, as macOS VMs need a login)")
	tunnel := fs.Bool("tunnel", false, "Join it through a reverse SSH tunnel this coordinator keeps open (for a host that can't reach it: a VPS with no tailnet)")
	tunnelPort := fs.Int("tunnel-port", 7743, "The port the tunnel listens on, on the host's 127.0.0.1")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, usage)
		fmt.Fprintln(os.Stderr, "Joins another machine over SSH, with your own ssh config and keys. Without SSH: takt join-command.")
		fs.PrintDefaults()
	}
	// takt join <host> --name x: flags may follow the host.
	var target string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		target, args = args[0], args[1:]
	}
	_ = fs.Parse(args)
	if target == "" && fs.NArg() == 1 {
		target = fs.Arg(0)
	} else if fs.NArg() > 0 || target == "" {
		fatal(errors.New(usage))
	}
	bin := os.Getenv("TAKT_SSH")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("ssh"); err != nil {
			fatal(errors.New("takt join needs ssh on this machine; without it, run takt join-command and paste its line on the other machine"))
		}
	}
	if *name == "" {
		*name = hostShortName(target)
	}
	r := sshRunner{bin: bin, host: target, tty: stdinIsTerminal()}
	client := coord.NewClient(stateDir)
	ctx := context.Background()
	r.noAgents, r.perUser, r.whole = *noAgents, *perUser, *whole
	r.tunnel, r.tunnelPort = *tunnel, *tunnelPort
	if *tunnel && *host != "" {
		fatal(errors.New("--tunnel and --host both say how the host reaches the coordinator: give one"))
	}
	if err := joinHost(ctx, client, r, *name, coord.JoinOptions{NotUsed: *notUsed, Host: *host}, os.Stdout, 2*time.Minute); err != nil {
		fatal(err)
	}
}

// joinClient is what joinHost asks of the coordinator.
type joinClient interface {
	JoinCommand(ctx context.Context, opts coord.JoinOptions) (coord.JoinLines, []string, error)
	Machines(ctx context.Context) ([]model.Machine, error)
	TunnelKey(ctx context.Context) (string, error)
	AddTunnel(ctx context.Context, t coord.Tunnel) error
}

func joinHost(ctx context.Context, client joinClient, r sshRunner, name string, opts coord.JoinOptions, out io.Writer, wait time.Duration) error {
	if ms, err := client.Machines(ctx); err == nil {
		for _, m := range ms {
			if m.Name == name {
				return fmt.Errorf("the fleet has a machine named %s already: pick another with --name, or takt remove %s first", name, name)
			}
		}
	}
	fmt.Fprintf(out, "takt: looking at %s over ssh…\n", r.host)
	kind, err := remoteOS(ctx, r)
	if err != nil {
		return err
	}
	probeOpts := opts
	probeOpts.Probe = true
	probe, _, err := client.JoinCommand(ctx, probeOpts)
	if err != nil {
		return err
	}
	plan, err := planJoin(kind, probe, name, r.noAgents, r.perUser, r.whole)
	if err != nil {
		return err
	}
	if !r.tunnel {
		fmt.Fprintf(out, "takt: checking that %s reaches the coordinator at %s…\n", r.host, plan.base)
		_, err := r.output(ctx, plan.check)
		if err != nil && !(r.tty && kind == "unix" && askYes(fmt.Sprintf("%s\nJoin it through an SSH tunnel this coordinator keeps open instead?", unreachableHint(r.host, plan.base, err)))) {
			return unreachableHint(r.host, plan.base, err)
		}
		r.tunnel = err != nil
	}
	if r.tunnel {
		if kind != "unix" {
			return fmt.Errorf("a tunnel joins Linux and macOS hosts; %s needs to reach the coordinator: a tailnet, or --host <address it reaches>", r.host)
		}
		if r.tunnelPort <= 0 {
			r.tunnelPort = 7743
		}
		if err := openTunnel(ctx, client, r, name, out); err != nil {
			return err
		}
		opts.Host = fmt.Sprintf("127.0.0.1:%d", r.tunnelPort)
	}
	lines, _, err := client.JoinCommand(ctx, opts)
	if err != nil {
		return err
	}
	if plan, err = planJoin(kind, lines, name, r.noAgents, r.perUser, r.whole); err != nil {
		return err
	}
	where := "for the whole machine (sudo there asks for your password once)"
	if r.perUser {
		where = "for your login there"
	}
	fmt.Fprintf(out, "takt: installing Takt on %s %s and joining it as %s…\n", r.host, where, name)
	if err := r.stream(ctx, plan.install, out); err != nil {
		return fmt.Errorf("the install on %s failed (%v); its output is above", r.host, err)
	}
	deadline := time.Now().Add(wait)
	for {
		ms, _ := client.Machines(ctx)
		for _, m := range ms {
			if m.Name == name && m.Online {
				if opts.NotUsed || !m.PausedSince.IsZero() {
					fmt.Fprintf(out, "takt: %s joined; it runs no fleet jobs until takt machine set %s --jobs on\n", name, name)
				} else {
					fmt.Fprintf(out, "takt: %s joined; it runs jobs now\n", name)
				}
				if len(m.Features) > 0 {
					fmt.Fprintf(out, "  can run: %s (%d cores, %d GB)\n", strings.Join(m.Features, ", "), m.Cores, m.MemTotalMB/1024)
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s installed Takt but hasn't come online in %s: takt status shows what it still needs", name, wait)
		}
		time.Sleep(time.Second)
	}
}

// askYes asks a yes/no question on the terminal, yes by default.
func askYes(q string) bool {
	fmt.Printf("%s [Y/n]: ", q)
	var a string
	_, _ = fmt.Scanln(&a)
	a = strings.ToLower(strings.TrimSpace(a))
	return a == "" || strings.HasPrefix(a, "y")
}

// sshTarget is what the person's ssh config makes of a host: the address,
// login and port, for the coordinator's ssh, which may not have that
// config.
func sshTarget(ctx context.Context, r sshRunner) (host, user string, port int, err error) {
	out, err := exec.CommandContext(ctx, r.bin, "-G", r.host).Output()
	if err != nil {
		return "", "", 0, fmt.Errorf("reading the ssh config for %s: %v", r.host, err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		switch k {
		case "hostname":
			host = v
		case "user":
			user = v
		case "port":
			fmt.Sscan(v, &port)
		}
	}
	if host == "" {
		return "", "", 0, fmt.Errorf("ssh -G %s named no host", r.host)
	}
	return host, user, port, nil
}

// tunnelKeyLine is the authorized_keys line for the coordinator's tunnel
// key: no shell, no pty, no agent, nothing but listening on the host's
// 127.0.0.1:port.
func tunnelKeyLine(key string, port int) string {
	return fmt.Sprintf(`restrict,port-forwarding,permitlisten="127.0.0.1:%d",command="/bin/false" %s`, port, key)
}

// openTunnel puts the coordinator's tunnel key on the host, has the
// coordinator keep the tunnel open, and waits until the host reaches the
// coordinator through it.
func openTunnel(ctx context.Context, client joinClient, r sshRunner, name string, out io.Writer) error {
	key, err := client.TunnelKey(ctx)
	if err != nil {
		return err
	}
	if strings.ContainsAny(key, "'\n") || !strings.HasPrefix(key, "ssh-") {
		return errors.New("the coordinator's tunnel key doesn't look like one")
	}
	fields := strings.Fields(key)
	line := tunnelKeyLine(key, r.tunnelPort)
	fmt.Fprintf(out, "takt: letting the coordinator open an SSH tunnel to %s (its own key, allowed only to listen on 127.0.0.1:%d there)…\n", r.host, r.tunnelPort)
	add := `umask 077; mkdir -p ~/.ssh && touch ~/.ssh/authorized_keys && { grep -qF '` + fields[1] + `' ~/.ssh/authorized_keys || printf '%s\n' '` + line + `' >>~/.ssh/authorized_keys; }`
	if _, err := r.output(ctx, add); err != nil {
		return fmt.Errorf("adding the tunnel key on %s: %v", r.host, err)
	}
	host, user, port, err := sshTarget(ctx, r)
	if err != nil {
		return err
	}
	if err := client.AddTunnel(ctx, coord.Tunnel{Machine: name, Host: host, User: user, Port: port, Remote: r.tunnelPort}); err != nil {
		return err
	}
	check := fmt.Sprintf("curl -fsSk --max-time 5 https://127.0.0.1:%d/version", r.tunnelPort)
	var last error
	for i := 0; i < 30; i++ {
		if _, last = r.output(ctx, check); last == nil {
			fmt.Fprintf(out, "takt: %s reaches the coordinator through the tunnel\n", r.host)
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("the tunnel to %s didn't come up (%v): the coordinator's log says why (it logs in as %s with its own key)", r.host, last, user)
}
