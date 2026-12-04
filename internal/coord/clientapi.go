package coord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/gitship"
	"takt.now/takt/internal/model"
)

// The client API (submit, status, wait, logs, cancel, machines, sleep and
// wake) is served twice: on the coordinator's Unix socket for its own
// machine, and under ClientPath on the port workers dial in on, for the CLI
// and MCP on every other joined machine. There a request carries that
// machine's worker token, so nothing new is handed out: the identity the
// join line wrote for the worker is the identity of its CLI too.

// pendingTokenWait is how long a request with a join token no worker has
// connected with yet waits for the worker (remoteClientAPI).
var pendingTokenWait = 10 * time.Second

type clientMachineKey struct{}

// clientMachine is the joined machine a request came from over HTTPS, or ""
// for the coordinator's own socket.
func clientMachine(r *http.Request) string {
	name, _ := r.Context().Value(clientMachineKey{}).(string)
	return name
}

// remoteClientAPI serves the client API to joined machines: a token that
// names a joined, unrevoked machine, or 401.
func (c *Coordinator) remoteClientAPI() http.Handler {
	mux := http.NewServeMux()
	c.addRoutes(mux, true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Takt-Version", model.BuildVersion)
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		name := ""
		if ok && tok != "" {
			name = c.tokens.machineFor(tok)
			// Right after a join the machine's CLI can ask before its
			// worker has connected and bound the token to its name: it
			// waits for that a little, then says what is going on.
			for deadline := time.Now().Add(pendingTokenWait); name == "" && c.tokens.pending(tok); {
				if time.Now().After(deadline) {
					http.Error(w, "this machine joined the fleet, and its worker hasn't connected to the coordinator yet: try again in a few seconds (if it stays this way, the worker's log on this machine says why)", http.StatusServiceUnavailable)
					return
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(200 * time.Millisecond):
				}
				name = c.tokens.machineFor(tok)
			}
		}
		if name == "" {
			http.Error(w, "unknown or revoked token: this machine isn't part of a Takt fleet; run the join command from the coordinator (takt join-command)", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientMachineKey{}, name)))
	})
}

// MaxBundleBytes bounds one snapshot upload.
const MaxBundleBytes = 4 << 30

func (c *Coordinator) bareRepo(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !gitship.ValidRepoID.MatchString(id) {
		http.Error(w, "bad repository id", http.StatusBadRequest)
		return "", false
	}
	return filepath.Join(c.stateDir, "repos", id+".git"), true
}

// repoHaves lists the newest snapshots the coordinator holds of a
// repository, so a remote submitter bundles only what is new.
func (c *Coordinator) repoHaves(w http.ResponseWriter, r *http.Request) {
	bare, ok := c.bareRepo(w, r)
	if !ok {
		return
	}
	haves := gitship.Haves(bare, 64)
	if haves == nil {
		haves = []string{}
	}
	writeJSON(w, haves, nil)
}

// repoBundle takes a remote submitter's snapshot bundle into the bare
// repository workers are shipped from, as a local push would.
func (c *Coordinator) repoBundle(w http.ResponseWriter, r *http.Request) {
	bare, ok := c.bareRepo(w, r)
	if !ok {
		return
	}
	if err := os.MkdirAll(filepath.Join(c.stateDir, "repos"), 0o755); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	f, err := os.CreateTemp(filepath.Join(c.stateDir, "repos"), "upload-*.bundle")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, MaxBundleBytes))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		http.Error(w, "upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := gitship.ReceiveBundle(bare, f.Name()); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"}, nil)
}

// repoSetRef names a commit the coordinator already has (a base branch it
// got with an earlier snapshot).
func (c *Coordinator) repoSetRef(w http.ResponseWriter, r *http.Request) {
	bare, ok := c.bareRepo(w, r)
	if !ok {
		return
	}
	var in struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := gitship.SetRef(bare, in.Ref, in.SHA); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"}, nil)
}
