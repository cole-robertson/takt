//go:build !windows

package worker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/ssh"
)

// Takt talks to its Windows VMs over SSH: the image's OpenSSH Server, on a
// localhost port QEMU forwards to the guest. The key is the image's own,
// made when it was built, and so is the guest's host key, which every clone
// shares and the worker pins. SSH gives a job what the macOS VMs' guest
// agent does (a command with its output streamed back, stdin for the
// checkout) and needs nothing on the host but a free port.

// newWinKey writes a fresh ed25519 key to path and returns its public half
// as an authorized_keys line.
func newWinKey(path string) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "takt windows image")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))), nil
}

// waitWinSSH connects to a VM's sshd as takt, retrying until it answers or
// timeout. With hostKey set the guest must have that key; without it the
// first key is accepted and handed to seen (an image's build).
func waitWinSSH(ctx context.Context, port int, keyPath, hostKey string, timeout time.Duration, seen func(ssh.PublicKey)) (*ssh.Client, error) {
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, err
	}
	hostCB := func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if seen != nil {
			seen(key)
		}
		return nil
	}
	if hostKey != "" {
		want, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hostKey))
		if err != nil {
			return nil, fmt.Errorf("the image's host key: %w", err)
		}
		hostCB = ssh.FixedHostKey(want)
	}
	cfg := &ssh.ClientConfig{
		User:            "takt",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: hostCB,
		Timeout:         15 * time.Second,
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(timeout)
	lastErr := errors.New("no answer")
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			c, chans, reqs, herr := ssh.NewClientConn(conn, addr, cfg)
			if herr == nil {
				_ = conn.SetDeadline(time.Time{})
				return ssh.NewClient(c, chans, reqs), nil
			}
			conn.Close()
			lastErr = herr
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// winRun runs command in the guest (cmd.exe runs it, as OpenSSH's default
// shell on Windows) and returns its exit code; err is for a lost
// connection or ctx ending, not for the command failing.
func winRun(ctx context.Context, cl *ssh.Client, command string, stdin io.Reader, out io.Writer) (int, error) {
	sess, err := cl.NewSession()
	if err != nil {
		return 1, err
	}
	defer sess.Close()
	// The session copies stdout and stderr in goroutines of their own:
	// one writer for both must take one write at a time.
	w := &lockedWriter{w: out}
	sess.Stdout, sess.Stderr, sess.Stdin = w, w, stdin
	done := make(chan error, 1)
	go func() { done <- sess.Run(command) }()
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return 124, ctx.Err()
	case err := <-done:
		var ee *ssh.ExitError
		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &ee):
			return ee.ExitStatus(), nil
		}
		return 1, err
	}
}

// lockedWriter serializes writes from several goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// winRunOutput is winRun that collects the output, failing on a non-zero exit.
func winRunOutput(ctx context.Context, cl *ssh.Client, command string, stdin io.Reader) (string, error) {
	var buf bytes.Buffer
	code, err := winRun(ctx, cl, command, stdin, &buf)
	if err != nil {
		return buf.String(), err
	}
	if code != 0 {
		return buf.String(), fmt.Errorf("exit %d: %s", code, strings.TrimSpace(lastLines(buf.String(), 6)))
	}
	return buf.String(), nil
}

// powershellCommand runs a PowerShell script through -EncodedCommand, so
// nothing in it is cmd.exe's to parse. Text output: with -EncodedCommand and
// redirected streams PowerShell otherwise answers in CLIXML.
func powershellCommand(script string) string {
	// Progress records would come out as CLIXML on stderr.
	u := utf16.Encode([]rune("$ProgressPreference = 'SilentlyContinue'\n" + script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return "powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -InputFormat None -OutputFormat Text -EncodedCommand " + base64.StdEncoding.EncodeToString(b)
}

// shipToWindows copies a job's checkout into the guest as C:\w, with a
// shallow .git of its snapshot (and origin/<base> when there is one), like
// a CI checkout with fetch-depth 1, and the job's script as C:\takt\job.ps1.
// A tar stream over SSH: Windows has tar.exe built in, and it needs no
// shared folder (Windows' virtiofs would need WinFsp in the image).
func shipToWindows(ctx context.Context, cl *ssh.Client, checkout, baseBranch, script string) error {
	gitDir := checkout + ".wingit"
	defer os.RemoveAll(gitDir)
	if err := shallowGitDir(checkout, gitDir, baseBranch); err != nil {
		return fmt.Errorf("shallow git: %w", err)
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(writeJobTar(pw, checkout, gitDir, script)) }()
	_, err := winRunOutput(ctx, cl, `tar -xf - -C C:/`, pr)
	pr.Close()
	return err
}

// shallowGitDir makes dst a depth-1 .git of checkout's HEAD (detached) and
// of origin/<baseBranch>.
func shallowGitDir(checkout, dst, baseBranch string) error {
	_ = os.RemoveAll(dst)
	git := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"-C", dst}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_LFS_SKIP_SMUDGE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if out, err := exec.Command("git", "init", "--bare", "-q", dst).CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %v: %s", err, out)
	}
	src := "file://" + checkout
	if err := git("fetch", "-q", "--depth=1", src, "HEAD:refs/takt/head"); err != nil {
		return err
	}
	if baseBranch != "" {
		ref := "refs/remotes/origin/" + baseBranch
		if git("fetch", "-q", "--depth=1", src, ref+":"+ref) == nil {
			_ = git("symbolic-ref", "refs/remotes/origin/HEAD", ref)
		}
	}
	out, err := exec.Command("git", "-C", dst, "rev-parse", "refs/takt/head").Output()
	if err != nil {
		return err
	}
	if err := git("update-ref", "--no-deref", "HEAD", strings.TrimSpace(string(out))); err != nil {
		return err
	}
	if err := git("update-ref", "-d", "refs/takt/head"); err != nil {
		return err
	}
	return git("config", "core.bare", "false")
}

// writeJobTar writes the checkout as w/..., its shallow git as w/.git/...,
// and the job's script as takt/job.ps1. A symlink becomes a file holding
// its target, as Git for Windows checks symlinks out by default.
func writeJobTar(w io.Writer, checkout, gitDir, script string) error {
	tw := tar.NewWriter(w)
	now := time.Now()
	add := func(root, prefix string, skipGit bool) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			if skipGit && rel == ".git" {
				return filepath.SkipDir
			}
			name := prefix
			if rel != "." {
				name = prefix + "/" + filepath.ToSlash(rel)
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			switch {
			case d.IsDir():
				return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: info.ModTime()})
			case info.Mode()&fs.ModeSymlink != 0:
				target, err := os.Readlink(p)
				if err != nil {
					return err
				}
				if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(target)), ModTime: info.ModTime()}); err != nil {
					return err
				}
				_, err = io.WriteString(tw, target)
				return err
			case info.Mode().IsRegular():
				if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: int64(info.Mode().Perm()), Size: info.Size(), ModTime: info.ModTime()}); err != nil {
					return err
				}
				f, err := os.Open(p)
				if err != nil {
					return err
				}
				_, err = io.Copy(tw, f)
				f.Close()
				return err
			}
			return nil // sockets and such stay behind
		})
	}
	if err := add(checkout, "w", true); err != nil {
		return err
	}
	if gitDir != "" {
		if err := add(gitDir, "w/.git", false); err != nil {
			return err
		}
	}
	// A BOM, so Windows PowerShell reads the script as UTF-8.
	body := "\ufeff" + script
	if err := tw.WriteHeader(&tar.Header{Name: "takt/job.ps1", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), ModTime: now}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, body); err != nil {
		return err
	}
	return tw.Close()
}

// psQuote quotes s for PowerShell: a single-quoted string, which expands
// nothing. PowerShell takes curly single quotes for quotes too.
func psQuote(s string) string {
	r := strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")
	return "'" + r.Replace(s) + "'"
}

// winJobScript is C:\takt\job.ps1: the job's environment, its directory
// (sub, slash-separated, within C:\w), the index of the shallow git, then
// the prepare step and the command, each run by cmd.exe exactly as given
// (`cmd /c` semantics; PowerShell is there as powershell.exe). PowerShell
// sets the environment because it quotes any value; --% hands the command
// line to cmd.exe untouched.
func winJobScript(env []string, sub, prepare, cmdline string) string {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Continue'\n")
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !validEnvName(k) || strings.EqualFold(k, "PATH") || strings.EqualFold(k, "HOME") {
			continue // Linux paths would break the guest's own
		}
		fmt.Fprintf(&b, "$env:%s = %s\n", k, psQuote(v))
	}
	b.WriteString("Set-Location -LiteralPath 'C:\\w'\n")
	b.WriteString("if (Test-Path -LiteralPath '.git') { git reset -q }\n")
	if sub != "" {
		fmt.Fprintf(&b, "Set-Location -LiteralPath %s\n", psQuote(`C:\w\`+strings.ReplaceAll(sub, "/", `\`)))
	}
	if prepare != "" {
		fmt.Fprintf(&b, "$env:TAKT_PREPARE = %s\n", psQuote(prepare))
		b.WriteString("cmd.exe --% /d /s /c \"%TAKT_PREPARE%\"\n")
		b.WriteString("if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }\n")
	}
	fmt.Fprintf(&b, "$env:TAKT_COMMAND = %s\n", psQuote(cmdline))
	b.WriteString("cmd.exe --% /d /s /c \"%TAKT_COMMAND%\"\n")
	b.WriteString("exit $LASTEXITCODE\n")
	return b.String()
}

// winCommandLine turns a job's command into a cmd.exe command line. `takt
// run -- cargo build --release` arrives as single-quoted words for a POSIX
// shell; those are re-quoted the Windows way. A command given as one string
// (`takt run -- "cargo build && cargo test"`, or over MCP) goes as it is.
func winCommandLine(command string) string {
	argv, ok := splitQuotedWords(command)
	if !ok {
		return command
	}
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = winQuoteArg(a)
	}
	return strings.Join(q, " ")
}

// splitQuotedWords parses exactly what joinCommandArgs writes: words in
// single quotes, separated by one space, with '\” for a quote.
func splitQuotedWords(s string) ([]string, bool) {
	if !strings.HasPrefix(s, "'") {
		return nil, false
	}
	var words []string
	var cur strings.Builder
	i := 0
	for i < len(s) {
		if s[i] != '\'' {
			return nil, false
		}
		end := strings.IndexByte(s[i+1:], '\'')
		if end < 0 {
			return nil, false
		}
		cur.WriteString(s[i+1 : i+1+end])
		i += end + 2
		if strings.HasPrefix(s[i:], `\''`) {
			cur.WriteByte('\'')
			i += 2 // onto the quote that reopens the word
			continue
		}
		words = append(words, cur.String())
		cur.Reset()
		if i == len(s) {
			return words, true
		}
		if s[i] != ' ' {
			return nil, false
		}
		i++
	}
	return nil, false
}

// winQuoteArg quotes one argument for a Windows command line: the C
// runtime's rules for quotes and backslashes, and quotes around anything
// cmd.exe would read as its own.
func winQuoteArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"&|<>^()%!,;=") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		switch c {
		case '\\':
			slashes++
			continue
		case '"':
			b.WriteString(strings.Repeat(`\`, 2*slashes+1))
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat(`\`, 2*slashes))
	b.WriteByte('"')
	return b.String()
}

// artifactRoot is a directory to list for artifact patterns, and how deep.
type artifactRoot struct {
	dir   string // slash-separated, within C:\w; "" for C:\w itself
	depth int    // 0: only its own files
}

// artifactRoots are the directories a set of glob patterns can match in:
// each pattern's literal leading directories, as deep as its remaining
// segments go.
func artifactRoots(patterns []string) []artifactRoot {
	var roots []artifactRoot
	seen := map[artifactRoot]bool{}
	for _, p := range patterns {
		p = path.Clean(filepath.ToSlash(p))
		if p == "." || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") {
			continue
		}
		segs := strings.Split(p, "/")
		lit := 0
		for lit < len(segs)-1 && !strings.ContainsAny(segs[lit], `*?[\`) {
			lit++
		}
		r := artifactRoot{dir: strings.Join(segs[:lit], "/"), depth: len(segs) - lit - 1}
		if !seen[r] {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	return roots
}

// matchArtifacts picks the guest's files (slash-separated, within C:\w)
// that patterns match, as filepath.Glob would on the host.
func matchArtifacts(files, patterns []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range files {
		for _, p := range patterns {
			if ok, _ := path.Match(path.Clean(filepath.ToSlash(p)), f); ok && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	return out
}

// fetchWindowsArtifacts copies the files patterns match out of the guest's
// C:\w into checkout, where the coordinator collects them as from any job.
func fetchWindowsArtifacts(ctx context.Context, cl *ssh.Client, patterns []string, checkout string) (int, error) {
	roots := artifactRoots(patterns)
	if len(roots) == 0 {
		return 0, nil
	}
	var ps strings.Builder
	for _, r := range roots {
		dir := `C:\w`
		if r.dir != "" {
			dir += `\` + strings.ReplaceAll(r.dir, "/", `\`)
		}
		fmt.Fprintf(&ps, "Get-ChildItem -LiteralPath %s -Recurse -Depth %d -File -Force -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }\n", psQuote(dir), r.depth)
	}
	listing, err := winRunOutput(ctx, cl, powershellCommand(ps.String()), nil)
	if err != nil {
		return 0, err
	}
	var files []string
	for _, l := range strings.Split(listing, "\n") {
		l = strings.TrimSpace(l)
		if len(l) > 5 && strings.EqualFold(l[:5], `C:\w\`) {
			files = append(files, strings.ReplaceAll(l[5:], `\`, "/"))
		}
	}
	picked := matchArtifacts(files, patterns)
	if len(picked) == 0 {
		return 0, nil
	}
	sess, err := cl.NewSession()
	if err != nil {
		return 0, err
	}
	defer sess.Close()
	sess.Stdin = strings.NewReader(strings.Join(picked, "\n") + "\n")
	var stderr bytes.Buffer
	sess.Stderr = &stderr
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := sess.Start(`cd /d C:\w && tar -cf - -T -`); err != nil {
		return 0, err
	}
	n, xerr := extractTar(stdout, checkout)
	if werr := sess.Wait(); werr != nil && xerr == nil {
		xerr = fmt.Errorf("%v: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return n, xerr
}

// extractTar writes a tar's regular files under dir, refusing any path
// that would land outside it.
func extractTar(r io.Reader, dir string) (int, error) {
	tr := tar.NewReader(r)
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		rel := path.Clean(filepath.ToSlash(h.Name))
		if path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") || strings.Contains(rel, ":") {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return n, err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return n, err
		}
		if _, err := io.Copy(f, tr); err != nil {
			f.Close()
			return n, err
		}
		if err := f.Close(); err != nil {
			return n, err
		}
		n++
	}
}
