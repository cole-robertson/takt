package coord

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"text/template"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// Machines join by running one line the coordinator prints (takt
// join-command): it fetches the installer from the coordinator over TLS
// pinned to the coordinator's key, installs the binary and the worker
// service, and the worker dials in with a token. takt remove revokes the
// token, and the worker uninstalls itself when the coordinator says so.

// DefaultLinkAddr is where workers dial in and fetch the installer.
const DefaultLinkAddr = ":7743"

//go:embed install.sh.tmpl
var installScript string

type joinToken struct {
	Hash    string    `json:"hash"`              // sha256 of the token; the token itself is never kept
	Machine string    `json:"machine,omitempty"` // bound on first connect
	Created time.Time `json:"created"`
	Revoked bool      `json:"revoked,omitempty"`
}

type tokenStore struct {
	path string
	mu   sync.Mutex
}

// UnusedTokenTTL is how long a join token nobody used stays valid.
const UnusedTokenTTL = 24 * time.Hour

func (t *tokenStore) load() []joinToken {
	var all []joinToken
	if data, err := os.ReadFile(t.path); err == nil {
		_ = json.Unmarshal(data, &all)
	}
	out := all[:0]
	for _, tok := range all {
		if tok.Machine == "" && time.Since(tok.Created) > UnusedTokenTTL {
			continue // never used, and expired
		}
		out = append(out, tok)
	}
	return out
}

// forget drops a token nobody has used yet (a VM setup that failed).
func (t *tokenStore) forget(tok string) {
	h := hashToken(tok)
	t.mu.Lock()
	defer t.mu.Unlock()
	toks := t.load()
	out := toks[:0]
	for _, x := range toks {
		if x.Hash != h || x.Machine != "" {
			out = append(out, x)
		}
	}
	_ = t.save(out)
}

func (t *tokenStore) save(toks []joinToken) error {
	data, _ := json.MarshalIndent(toks, "", " ")
	tmp := t.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, t.path)
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// mint makes a new join token.
func (t *tokenStore) mint() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := "tkj_" + hex.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	toks := append(t.load(), joinToken{Hash: hashToken(tok), Created: time.Now()})
	return tok, t.save(toks)
}

var machineName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// auth checks a worker's token. An unused token binds to the name the
// worker gives; a machine that joins again under the same name (a wiped
// Mac) takes the name over and its older tokens stop working.
func (t *tokenStore) auth(tok string, hello link.Hello) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(hello.Machine, ".local"))
	if !machineName.MatchString(name) || name == "local" {
		return "", fmt.Errorf("machine name %q isn't usable; join with --name", hello.Machine)
	}
	h := hashToken(tok)
	t.mu.Lock()
	defer t.mu.Unlock()
	toks := t.load()
	for i := range toks {
		if toks[i].Hash != h {
			continue
		}
		if toks[i].Revoked {
			return "", link.ErrRevoked
		}
		if toks[i].Machine == "" {
			for j := range toks {
				if j != i && toks[j].Machine == name {
					toks[j].Revoked = true
				}
			}
			toks[i].Machine = name
			if err := t.save(toks); err != nil {
				return "", err
			}
		}
		return toks[i].Machine, nil
	}
	return "", errors.New("unknown token: run takt join-command on the coordinator for a new join line")
}

// machineFor returns the machine a joined, unrevoked token belongs to.
func (t *tokenStore) machineFor(tok string) string {
	h := hashToken(tok)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, x := range t.load() {
		if x.Hash == h && !x.Revoked {
			return x.Machine
		}
	}
	return ""
}

// revoke revokes every token of a machine.
func (t *tokenStore) revoke(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	toks := t.load()
	found := false
	for i := range toks {
		if toks[i].Machine == name && !toks[i].Revoked {
			toks[i].Revoked = true
			found = true
		}
	}
	_ = t.save(toks)
	return found
}

// linkHost is the name workers reach the coordinator by.
func linkHost() string {
	if h := os.Getenv("TAKT_LINK_HOST"); h != "" {
		return h
	}
	h, _ := os.Hostname()
	h = strings.TrimSuffix(h, ".local")
	return h + ".local"
}

// JoinCommand mints a token and returns the line that joins a machine.
func (c *Coordinator) JoinCommand() (string, error) {
	line, _, err := c.joinLine()
	return line, err
}

func (c *Coordinator) joinLine() (line, token string, err error) {
	if c.linkPin == "" {
		return "", "", errors.New("the coordinator isn't listening for workers (takt serve --link)")
	}
	tok, err := c.tokens.mint()
	if err != nil {
		return "", "", err
	}
	base := "https://" + net.JoinHostPort(linkHost(), c.linkPort)
	return fmt.Sprintf("curl -fsSk --pinnedpubkey '%s' %s/install | sh -s -- --token %s", c.linkPin, base, tok), tok, nil
}

// RemoveMachine forgets a machine and revokes its tokens; a joined worker
// uninstalls itself when it next dials in.
func (c *Coordinator) RemoveMachine(name string) error {
	m, ok, err := c.store.GetMachine(name)
	if err != nil {
		return err
	}
	revoked := c.tokens.revoke(name)
	if !ok && !revoked {
		return fmt.Errorf("no machine named %q", name)
	}
	if running, _ := c.store.ListJobsByStates(model.StateRunning); ok {
		for _, j := range running {
			if j.Machine == name {
				_ = c.Cancel(j.ID, "machine removed")
			}
		}
	}
	if ok && m.Link {
		c.hub.Drop(name)
	}
	if err := c.store.DeleteMachine(name); err != nil {
		return err
	}
	c.triggerTick()
	return nil
}

// ServeLink listens for workers: their links, the installer, and binaries.
func (c *Coordinator) ServeLink(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	_, c.linkPort, _ = net.SplitHostPort(ln.Addr().String())
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{c.linkCert}, MinVersion: tls.VersionTLS12})
	mux := http.NewServeMux()
	mux.Handle(link.ConnectPath, c.hub)
	mux.HandleFunc("GET /install", c.serveInstaller)
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, model.BuildVersion)
	})
	mux.HandleFunc("GET /bin/{file}", c.serveBinary)
	mux.HandleFunc("POST /worker/bye", c.workerBye)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 15 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	err = srv.Serve(tlsLn)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (c *Coordinator) serveInstaller(w http.ResponseWriter, r *http.Request) {
	tmpl, err := template.New("install").Delims("[[", "]]").Parse(installScript)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript")
	_ = tmpl.Execute(w, map[string]string{
		"URL":     "https://" + r.Host,
		"Pin":     c.linkPin,
		"Version": model.BuildVersion,
	})
}

// BinDir holds the takt binaries the coordinator serves to workers,
// takt-<os>-<arch>, put there by script/deploy-local.
func BinDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "takt", "bin")
}

var binaryName = regexp.MustCompile(`^takt-(linux|darwin)-(amd64|arm64)$`)

func (c *Coordinator) serveBinary(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if !binaryName.MatchString(file) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Takt-Version", model.BuildVersion)
	http.ServeFile(w, r, filepath.Join(BinDir(), file))
}

// workerBye records that a worker's system is shutting down.
func (c *Coordinator) workerBye(w http.ResponseWriter, r *http.Request) {
	name := c.tokens.machineFor(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if name == "" {
		http.Error(w, "unknown machine", http.StatusUnauthorized)
		return
	}
	if m, ok, _ := c.store.GetMachine(name); ok {
		m.ShutDownAt = time.Now()
		_ = c.store.UpsertMachine(m)
		fmt.Fprintf(os.Stderr, "takt: %s is shutting down\n", name)
	}
	w.WriteHeader(http.StatusNoContent)
}

// linkConnected registers a worker that dialed in and probes it at once.
func (c *Coordinator) linkConnected(name string, hello link.Hello) {
	m, ok, _ := c.store.GetMachine(name)
	if !ok {
		m = model.Machine{Name: name, OS: hello.OS, Arch: hello.Arch}
	}
	m.Link = true
	m.SSHHost = ""
	m.Version = hello.Version
	m.ShutDownAt = time.Time{}
	_ = c.store.UpsertMachine(m)
	c.mu.Lock()
	if _, ok := c.hbState[name]; !ok {
		c.hbState[name] = &machineHeartbeat{lastSeen: time.Now(), retryBackoff: OfflineRetryBase}
	}
	if hb := c.hbState[name]; hb != nil {
		hb.nextRetryAt = time.Time{}
	}
	c.mu.Unlock()
	fmt.Fprintf(os.Stderr, "takt: %s connected (takt %s, %s/%s)\n", name, hello.Version, hello.OS, hello.Arch)
	go c.probeRemoteMachine(m)
	if hello.OS == "darwin" {
		go func() {
			// The first setup downloads a VM image, which can take hours on a
			// slow line; keep trying while the Mac stays connected.
			for c.hub.Connected(name) && !c.ensureLinuxVM(name, hello) {
				time.Sleep(10 * time.Minute)
			}
		}()
	}
}

// ensureLinuxVM has a Mac keep its Linux VM running and joined: a Linux
// worker of its own, named <mac>-linux, for the Mac's share of Linux jobs.
func (c *Coordinator) ensureLinuxVM(mac string, hello link.Hello) bool {
	vm := mac + "-linux"
	c.mu.Lock()
	if c.vmBusy == nil {
		c.vmBusy = map[string]bool{}
	}
	if c.vmBusy[mac] {
		c.mu.Unlock()
		return true // another attempt is running
	}
	c.vmBusy[mac] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.vmBusy, mac)
		c.mu.Unlock()
	}()
	args := []string{"linux-vm", "--name", vm}
	if hello.LocalIP != "" {
		args = append(args, "--hosts", linkHost()+"="+hello.LocalIP)
	}
	minted := ""
	if existing, ok, _ := c.store.GetMachine(vm); !ok || !existing.Link {
		line, tok, err := c.joinLine()
		minted = tok
		if err != nil {
			fmt.Fprintf(os.Stderr, "takt: no join line for %s: %v\n", vm, err)
			return false
		}
		// tart exec gives no user session; the worker's systemd user unit needs one.
		args = append(args, "--join", "export XDG_RUNTIME_DIR=/run/user/$(id -u); "+line+" --name "+vm)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	var stderr strings.Builder
	code, err := c.hub.Exec(ctx, mac, args, nil, nil, &stderr)
	if err != nil || code != 0 {
		fmt.Fprintf(os.Stderr, "takt: %s's Linux VM: exit %d %v: %s\n", mac, code, err, strings.TrimSpace(stderr.String()))
		if minted != "" {
			c.tokens.forget(minted) // the next attempt mints its own
		}
		return false
	}
	fmt.Fprintf(os.Stderr, "takt: %s's Linux VM %s is up\n", mac, vm)
	return true
}

func (c *Coordinator) linkDisconnected(name string) {
	fmt.Fprintf(os.Stderr, "takt: %s disconnected\n", name)
	if m, ok, _ := c.store.GetMachine(name); ok {
		go c.probeRemoteMachine(m)
	}
}
