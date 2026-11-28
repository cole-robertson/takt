package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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

func (c *Client) EnqueueLand(ctx context.Context, req LandRequest) (model.LandEntry, error) {
	var out model.LandEntry
	err := c.doJSON(ctx, "POST", "/land", req, &out)
	return out, err
}

func (c *Client) ListLand(ctx context.Context, repoRoot string) ([]model.LandEntry, error) {
	var out []model.LandEntry
	path := "/land"
	if repoRoot != "" {
		path += "?repo=" + repoRoot
	}
	err := c.doJSON(ctx, "GET", path, nil, &out)
	return out, err
}

func (c *Client) WaitLand(ctx context.Context, id string) (model.LandEntry, error) {
	var out model.LandEntry
	err := c.doJSON(ctx, "GET", "/land/"+id+"/wait", nil, &out)
	return out, err
}

func (c *Client) CancelLand(ctx context.Context, target string) error {
	return c.doJSON(ctx, "POST", "/land/"+target+"/cancel", nil, nil)
}

func (c *Client) FrontLand(ctx context.Context, target string) error {
	return c.doJSON(ctx, "POST", "/land/"+target+"/front", nil, nil)
}

func (c *Client) Wait(ctx context.Context, jobID string) (model.Job, error) {
	var out model.Job
	err := c.doJSON(ctx, "GET", "/jobs/"+jobID+"/wait", nil, &out)
	return out, err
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

func (c *Client) CancelGroup(ctx context.Context, groupID string) error {
	return c.doJSON(ctx, "POST", "/groups/"+groupID+"/cancel", nil, nil)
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
