package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"takt.now/takt/internal/model"
)

// Client talks to the local coordinator over its Unix socket.
type Client struct {
	sock string
	http *http.Client
}

func NewClient(stateDir string) *Client {
	sock := SocketPath(stateDir)
	return &Client{
		sock: sock,
		http: &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
				},
			},
		},
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://takt"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect to takt coordinator (%s): %w (is `takt serve` running?)", c.sock, err)
	}
	defer resp.Body.Close()
	if coordVer := resp.Header.Get("X-Takt-Version"); coordVer != model.BuildVersion {
		disp := coordVer
		if disp == "" {
			disp = "unknown/older"
		}
		fmt.Fprintf(os.Stderr, "takt: WARNING coordinator version (%s) != client version (%s); drain and restart takt.service\n", disp, model.BuildVersion)
		if method == "POST" && path == "/submit" {
			if sr, ok := in.(SubmitRequest); ok && (len(sr.Env) > 0 || sr.SnapshotRef != "" || len(sr.SealedSecrets) > 0) {
				return fmt.Errorf("refusing to submit job with --env/snapshot/secrets to older coordinator (%s != %s); restart takt.service", disp, model.BuildVersion)
			}
		}
	}
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("coordinator %s %s: %s", method, path, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (c *Client) Submit(ctx context.Context, j model.Job) (model.Job, error) {
	req := SubmitRequest{
		Job:           j,
		SealedSecrets: j.SealedSecrets,
	}
	var out model.Job
	err := c.doJSON(ctx, "POST", "/submit", req, &out)
	return out, err
}

func (c *Client) Wait(ctx context.Context, jobID string) (model.Job, error) {
	backoff := 200 * time.Millisecond
	for {
		var out model.Job
		err := c.doJSON(ctx, "GET", "/jobs/"+jobID+"/wait", nil, &out)
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil || !isTransientCoordError(err) {
			return model.Job{}, err
		}
		// Coordinator may be restarting (e.g. deploy-local); reconnect and keep waiting.
		select {
		case <-ctx.Done():
			return model.Job{}, ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < time.Second {
			backoff *= 2
			if backoff > time.Second {
				backoff = time.Second
			}
		}
	}
}

func isTransientCoordError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "connect to takt coordinator") ||
		strings.Contains(s, "EOF") ||
		strings.Contains(s, "connection refused") ||
		strings.Contains(s, "connection reset") ||
		strings.Contains(s, "broken pipe") ||
		strings.Contains(s, "no such file or directory")
}

func (c *Client) GetJob(ctx context.Context, jobID string) (model.Job, error) {
	var out model.Job
	err := c.doJSON(ctx, "GET", "/jobs/"+jobID, nil, &out)
	return out, err
}

func (c *Client) Status(ctx context.Context) (model.StatusSummary, error) {
	var out model.StatusSummary
	err := c.doJSON(ctx, "GET", "/status", nil, &out)
	return out, err
}

func (c *Client) Machines(ctx context.Context) ([]model.Machine, error) {
	var out []model.Machine
	err := c.doJSON(ctx, "GET", "/machines", nil, &out)
	return out, err
}

func (c *Client) AddMachine(ctx context.Context, m model.Machine) error {
	return c.doJSON(ctx, "POST", "/machines", m, nil)
}

func (c *Client) Cancel(ctx context.Context, jobID string) error {
	return c.doJSON(ctx, "POST", "/jobs/"+jobID+"/cancel", nil, nil)
}

func (c *Client) Unpin(ctx context.Context, jobID string) (model.Job, error) {
	var out model.Job
	err := c.doJSON(ctx, "POST", "/jobs/"+jobID+"/unpin", nil, &out)
	return out, err
}

func (c *Client) CancelGroup(ctx context.Context, groupID string) error {
	return c.doJSON(ctx, "POST", "/groups/"+groupID+"/cancel", nil, nil)
}

// JoinCommand asks the coordinator for a line that joins a machine.
func (c *Client) JoinCommand(ctx context.Context) (string, []string, error) {
	var out struct {
		Line  string   `json:"line"`
		Hosts []string `json:"hosts"`
	}
	err := c.doJSON(ctx, "POST", "/join-command", nil, &out)
	return out.Line, out.Hosts, err
}

// RemoveMachine forgets a machine and revokes its tokens.
func (c *Client) RemoveMachine(ctx context.Context, name string) error {
	return c.doJSON(ctx, "DELETE", "/machines/"+url.PathEscape(name), nil, nil)
}

// Sleep puts a machine to sleep.
func (c *Client) Sleep(ctx context.Context, name string) error {
	return c.doJSON(ctx, "POST", "/machines/"+url.PathEscape(name)+"/sleep", nil, nil)
}

// Wake wakes a machine and returns how long it took to come back.
func (c *Client) Wake(ctx context.Context, name string) (time.Duration, error) {
	var out struct {
		TookSec float64 `json:"took_sec"`
	}
	err := c.doJSON(ctx, "POST", "/machines/"+url.PathEscape(name)+"/wake", nil, &out)
	return time.Duration(out.TookSec * float64(time.Second)), err
}

// SetAutoSleep turns a machine's auto-sleep on or off.
func (c *Client) SetAutoSleep(ctx context.Context, name string, on bool) error {
	return c.doJSON(ctx, "POST", "/machines/"+url.PathEscape(name)+"/settings", map[string]bool{"auto_sleep": on}, nil)
}

func (c *Client) Drain(ctx context.Context) error {
	return c.doJSON(ctx, "POST", "/drain", nil, nil)
}

func (c *Client) Logs(ctx context.Context, jobID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://takt/jobs/"+jobID+"/logs", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("%s", strings.TrimSpace(string(msg)))
	}
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}
