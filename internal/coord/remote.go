package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	taktssh "takt.now/takt/internal/ssh"
	"takt.now/takt/internal/worker"
)

// remote is how the coordinator reaches one worker machine: over the link a
// joined worker dialed in on, or over SSH for machines added the old way
// until every machine has joined.
type remote interface {
	Probe(ctx context.Context) (model.Machine, error)
	StartDetachedJob(ctx context.Context, req worker.ExecRequest) error
	AttachJob(ctx context.Context, jobID string, attempt int, offset int64, out io.Writer) worker.ExecResult
	FreezeJob(ctx context.Context, jobID string) error
	StopJob(ctx context.Context, jobID string) error
	ReapJobs(ctx context.Context, keep []string, grace time.Duration) (worker.ReapResult, error)
	CheckTools(ctx context.Context, tools []string) ([]string, error)
	// ReceiveBundle fetches a git bundle into the worker's mirror of repoID.
	ReceiveBundle(ctx context.Context, repoID, ref string, bundle io.Reader) error
	// CollectArtifacts returns a gzipped tar of the files matching patterns
	// in job jobID's checkout of repoID on the worker, or in workDir for a
	// job that ran in place.
	CollectArtifacts(ctx context.Context, repoID, jobID, workDir string, patterns []string) ([]byte, error)
}

func (c *Coordinator) remoteFor(m model.Machine) remote {
	if m.Link {
		return &linkRemote{hub: c.hub, name: m.Name}
	}
	c.sshPool.SetTargetOS(m.SSHHost, m.OS)
	return &sshRemote{pool: c.sshPool, m: m}
}

// unreachable says whether a failed call means the machine can't be reached
// at all (so it is offline), not that it was slow.
func unreachable(err error) bool {
	return errors.Is(err, link.ErrNotConnected) || taktssh.IsUnreachable(err)
}

type linkRemote struct {
	hub  *link.Hub
	name string
}

func (r *linkRemote) run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) (string, error) {
	var stderr bytes.Buffer
	code, err := r.hub.Exec(ctx, r.name, args, stdin, stdout, &stderr)
	if err != nil {
		return stderr.String(), err
	}
	if code != 0 {
		return stderr.String(), fmt.Errorf("takt worker %s on %s exited %d: %s", args[0], r.name, code, strings.TrimSpace(lastLines(stderr.String(), 3)))
	}
	return stderr.String(), nil
}

func (r *linkRemote) Probe(ctx context.Context) (model.Machine, error) {
	var out bytes.Buffer
	if _, err := r.run(ctx, []string{"probe", r.name, ""}, nil, &out); err != nil {
		return model.Machine{}, err
	}
	var m model.Machine
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &m); err != nil {
		return model.Machine{}, fmt.Errorf("decode probe from %s: %w", r.name, err)
	}
	m.Link = true
	m.SSHHost = ""
	return m, nil
}

func (r *linkRemote) StartDetachedJob(ctx context.Context, req worker.ExecRequest) error {
	body, _ := json.Marshal(req)
	_, err := r.run(ctx, []string{"start"}, bytes.NewReader(body), io.Discard)
	return err
}

func (r *linkRemote) AttachJob(ctx context.Context, jobID string, attempt int, offset int64, out io.Writer) worker.ExecResult {
	var stderr bytes.Buffer
	code, err := r.hub.Exec(ctx, r.name, []string{"attach", jobID, strconv.Itoa(attempt), strconv.FormatInt(offset, 10)}, nil, out, &stderr)
	if res, ok := worker.ParseResultMarker(stderr.String()); ok {
		return res
	}
	if err != nil {
		return worker.ExecResult{ExitCode: 1, InfraError: "link: " + err.Error()}
	}
	return worker.ExecResult{ExitCode: code}
}

func (r *linkRemote) FreezeJob(ctx context.Context, jobID string) error {
	_, err := r.run(ctx, []string{"freeze", jobID}, nil, io.Discard)
	return err
}

func (r *linkRemote) StopJob(ctx context.Context, jobID string) error {
	_, err := r.run(ctx, []string{"stop", jobID}, nil, io.Discard)
	return err
}

func (r *linkRemote) ReapJobs(ctx context.Context, keep []string, grace time.Duration) (worker.ReapResult, error) {
	body, _ := json.Marshal(map[string]any{"keep": keep, "grace_sec": int(grace.Seconds())})
	var out bytes.Buffer
	if _, err := r.run(ctx, []string{"reap"}, bytes.NewReader(body), &out); err != nil {
		return worker.ReapResult{}, err
	}
	var res worker.ReapResult
	err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &res)
	return res, err
}

func (r *linkRemote) CheckTools(ctx context.Context, tools []string) ([]string, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	var out bytes.Buffer
	if _, err := r.run(ctx, append([]string{"check-tools"}, tools...), nil, &out); err != nil {
		return nil, err
	}
	var found []string
	err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &found)
	return found, err
}

func (r *linkRemote) ReceiveBundle(ctx context.Context, repoID, ref string, bundle io.Reader) error {
	_, err := r.run(ctx, []string{"receive-bundle", repoID, ref}, bundle, io.Discard)
	return err
}

func (r *linkRemote) CollectArtifacts(ctx context.Context, repoID, jobID, workDir string, patterns []string) ([]byte, error) {
	var out bytes.Buffer
	_, err := r.run(ctx, append([]string{"collect-artifacts", repoID, jobID, workDir}, patterns...), nil, &out)
	return out.Bytes(), err
}

// sshRemote reaches a machine added with takt add, over SSH.
type sshRemote struct {
	pool *taktssh.Pool
	m    model.Machine
}

func (r *sshRemote) Probe(ctx context.Context) (model.Machine, error) {
	return r.pool.Probe(ctx, r.m.Name, r.m.SSHHost)
}
func (r *sshRemote) StartDetachedJob(ctx context.Context, req worker.ExecRequest) error {
	return r.pool.StartDetachedJob(ctx, r.m.SSHHost, req)
}
func (r *sshRemote) AttachJob(ctx context.Context, jobID string, attempt int, offset int64, out io.Writer) worker.ExecResult {
	return r.pool.AttachJob(ctx, r.m.SSHHost, jobID, attempt, offset, out)
}
func (r *sshRemote) FreezeJob(ctx context.Context, jobID string) error {
	return r.pool.FreezeJob(ctx, r.m.SSHHost, jobID)
}
func (r *sshRemote) StopJob(ctx context.Context, jobID string) error {
	return r.pool.StopJob(ctx, r.m.SSHHost, jobID)
}
func (r *sshRemote) ReapJobs(ctx context.Context, keep []string, grace time.Duration) (worker.ReapResult, error) {
	return r.pool.ReapJobs(ctx, r.m.SSHHost, keep, grace)
}
func (r *sshRemote) CheckTools(ctx context.Context, tools []string) ([]string, error) {
	return r.pool.CheckTools(ctx, r.m.SSHHost, tools)
}

func (r *sshRemote) ReceiveBundle(ctx context.Context, repoID, ref string, bundle io.Reader) error {
	dir := `${XDG_CACHE_HOME:-$HOME/.cache}`
	if r.m.OS == "darwin" {
		dir = `$HOME/Library/Caches`
	}
	cmd := fmt.Sprintf(
		`sh -c 'dir="%s/takt/mirrors/%s.git"; mkdir -p "$dir"; [ -f "$dir/HEAD" ] || git -C "$dir" init --bare -q; tmp=$(mktemp); cat > "$tmp"; git -C "$dir" fetch --force -q "$tmp" "%s:%s"; rc=$?; rm -f "$tmp"; exit $rc'`,
		dir, repoID, ref, ref)
	var stderr bytes.Buffer
	if err := r.pool.Run(ctx, r.m.SSHHost, cmd, bundle, nil, &stderr); err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (r *sshRemote) CollectArtifacts(ctx context.Context, repoID, jobID, workDir string, patterns []string) ([]byte, error) {
	dir := fmt.Sprintf("%q", workDir)
	if repoID != "" && jobID != "" {
		dir = fmt.Sprintf(`"${XDG_CACHE_HOME:-$HOME/.cache}/takt/worktrees/%s/%s"`, repoID, jobID)
		if r.m.OS == "darwin" {
			dir = fmt.Sprintf(`"$HOME/Library/Caches/takt/worktrees/%s/%s"`, repoID, jobID)
		}
	}
	var quoted []string
	for _, p := range patterns {
		quoted = append(quoted, "'"+strings.ReplaceAll(p, "'", `'\''`)+"'")
	}
	// The script goes to /bin/sh on stdin so login shells like fish never glob or misquote it.
	script := fmt.Sprintf("cd %s || exit 1\nfiles=\"\"\nfor p in %s; do\n  for f in $p; do\n    [ -f \"$f\" ] && files=\"$files $f\"\n  done\ndone\nif [ -n \"$files\" ]; then\n  COPYFILE_DISABLE=1 tar -czf - $files\nfi\n",
		dir, strings.Join(quoted, " "))
	var out, stderr bytes.Buffer
	if err := r.pool.Run(ctx, r.m.SSHHost, "/bin/sh", strings.NewReader(script), &out, &stderr); err != nil {
		return nil, fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
