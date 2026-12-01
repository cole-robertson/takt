package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"takt.now/takt/internal/config"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/protect"
)

const queueNeverVetoes = "Takt queues work across your machines; it never vetoes a task. Submit work and wait for the result rather than skipping verification."

type SubmitInput struct {
	Command      string   `json:"command,omitempty" jsonschema:"Shell command to execute (or give job instead)"`
	Job          string   `json:"job,omitempty" jsonschema:"A job named in the project's takt.yml (e.g. test), instead of command: runs its command with its needs, size, env and secrets; other arguments given here win"`
	WorkDir      string   `json:"work_dir,omitempty" jsonschema:"Working directory on the target machine"`
	Kind         string   `json:"kind,omitempty" jsonschema:"Job kind/name for speed/RAM history and dashboard (e.g. rails-unit, rails-system)"`
	Name         string   `json:"name,omitempty" jsonschema:"Job name (alias of kind)"`
	Cores        int      `json:"cores,omitempty" jsonschema:"CPU cores needed; omit to size from history (1 for a new kind)"`
	MemMB        int      `json:"mem_mb,omitempty" jsonschema:"RAM needed in MB; omit to size from history (2048 for a new kind)"`
	GPUMemMB     int      `json:"gpu_mem_mb,omitempty" jsonschema:"GPU VRAM needed in MB"`
	Features     []string `json:"features,omitempty" jsonschema:"What the job needs, never a machine: e.g. darwin (macOS VM), xcode or ios-simulator, arm64 or amd64, or the GPU capability the job uses: cuda, nvenc, vaapi, vulkan, opengl, rocm or metal (plain gpu means cuda). Leave empty by default: jobs go wherever there is room"`
	Here         bool     `json:"here,omitempty" jsonschema:"Run on this machine in the working directory as it is. Only for this machine's running services (a dev server you look at, the local database, a browser against the local app) or attached devices; never for tests or builds"`
	Exclusive    bool     `json:"exclusive,omitempty" jsonschema:"Run alone on the machine (for benchmarks)"`
	Priority     string   `json:"priority,omitempty" jsonschema:"Priority class: P0 (urgent/ship), P1 (check, default), P2 (explore), or P3 (idle)"`
	GroupID      string   `json:"group_id,omitempty" jsonschema:"Shared group ID for related jobs"`
	FailFast     bool     `json:"fail_fast,omitempty" jsonschema:"Cancel sibling jobs in group_id if this job fails"`
	SupersedeKey string   `json:"supersede_key,omitempty" jsonschema:"Cancel older queued/running jobs with the same key"`
	NoCache      bool     `json:"no_cache,omitempty" jsonschema:"Never attach to an identical job already running"`
	TimeoutSec   int      `json:"timeout_sec,omitempty" jsonschema:"Hard timeout in seconds"`
	Env          []string `json:"env,omitempty" jsonschema:"Plain environment variables (NAME or NAME=VALUE) to forward; secrets stay in [secrets]"`
	Artifacts    []string `json:"artifacts,omitempty" jsonschema:"Output artifact paths or globs to copy back to work_dir after completion"`
}

type WaitInput struct {
	JobID string `json:"job_id" jsonschema:"Job ID returned by submit"`
}

type LogsInput struct {
	JobID string `json:"job_id" jsonschema:"Job ID"`
	Lines int    `json:"lines,omitempty" jsonschema:"Number of trailing lines to return (default 100)"`
}

type MachineInput struct {
	Machine string `json:"machine" jsonschema:"the machine's name, as takt status shows it"`
}

type CancelInput struct {
	JobID   string `json:"job_id,omitempty" jsonschema:"Job ID to cancel"`
	GroupID string `json:"group_id,omitempty" jsonschema:"Group ID to cancel all jobs in"`
}

type EmptyInput struct{}

type MachineSettingInput struct {
	Machine string `json:"machine" jsonschema:"the machine's name, as the capabilities tool lists it"`
	Setting string `json:"setting" jsonschema:"windows (Windows VMs), macos (macOS VMs) or linux_vm (a Mac's Linux VM for container jobs)"`
	On      bool   `json:"on" jsonschema:"true turns it on, false turns it off"`
}

// ServeStdio runs the Takt MCP server over stdin/stdout.
func ServeStdio(ctx context.Context, stateDir string) error {
	return newServer(coord.NewClient(stateDir)).Run(ctx, &mcp.StdioTransport{})
}

// sessionLabel names the agent session calling, for the coordinator's log
// of a setting it changed: its MCP client and TAKT_SESSION when set, else
// the directory it works in.
func sessionLabel(req *mcp.CallToolRequest) string {
	label := "an agent"
	if req != nil && req.Session != nil {
		if params := req.Session.InitializeParams(); params != nil && params.ClientInfo != nil && params.ClientInfo.Name != "" {
			label = params.ClientInfo.Name
		}
	}
	if s := os.Getenv("TAKT_SESSION"); s != "" {
		return label + ", " + s
	}
	if wd, err := os.Getwd(); err == nil {
		label += " in " + filepath.Base(wd)
	}
	return label
}

func newServer(client *coord.Client) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "takt",
		Version: "0.1.0",
	}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "submit",
		Description: "Queue a command; Takt places it wherever there is room by what it needs, never on a named machine. Linux jobs run in the project's own container (its devcontainer or Dockerfile); darwin and xcode jobs run in a fresh macOS VM. Give job to run a job named in the project's takt.yml instead of a command. Leave features empty by default. Use here only for this machine's running services or attached devices. For special needs, check the capabilities tool first: a job no machine can ever run is refused with the reason. Returns immediately with the final result if it finishes within 10s, otherwise returns job_id and state. " + queueNeverVetoes,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in SubmitInput) (*mcp.CallToolResult, any, error) {
		named, err := resolveJob(&in)
		if err != nil {
			return nil, nil, err
		}
		prio, err := model.ParsePriority(in.Priority)
		if err != nil {
			return nil, nil, err
		}
		effectiveKind := in.Kind
		if effectiveKind == "" {
			effectiveKind = in.Name
		}
		here := in.Here || hasFeature(in.Features, "local")
		requester := "MCP"
		if req != nil && req.Session != nil {
			if params := req.Session.InitializeParams(); params != nil && params.ClientInfo != nil && params.ClientInfo.Name != "" {
				requester = params.ClientInfo.Name
			}
		}
		project := ""
		if in.WorkDir != "" {
			project = filepath.Base(in.WorkDir)
		}
		job := model.Job{
			Command:      in.Command,
			WorkDir:      in.WorkDir,
			Env:          in.Env,
			Artifacts:    in.Artifacts,
			Kind:         effectiveKind,
			Project:      project,
			RequestedBy:  requester,
			Priority:     prio,
			GroupID:      in.GroupID,
			FailFast:     in.FailFast,
			SupersedeKey: in.SupersedeKey,
			NoCache:      in.NoCache,
			TimeoutSec:   in.TimeoutSec,
			Here:         here,
			// It returns while the job may still be queued, and the agent
			// waits later: a job without a waiter mustn't count as abandoned.
			Detached: true,
			Needs: model.Needs{
				Cores:     in.Cores,
				MemMB:     in.MemMB,
				GPUMemMB:  in.GPUMemMB,
				Features:  in.Features,
				Exclusive: in.Exclusive,
			},
		}
		if named != nil {
			named.Apply(&job)
		}
		var aliased bool
		job.Needs.Features, aliased = model.CanonicalFeatures(job.Needs.Features)
		if !job.Here {
			machines, _ := client.Machines(ctx)
			sealed, err := coord.ShipProject(ctx, client, machines, &job)
			if err != nil {
				return nil, nil, err
			}
			job.SealedSecrets = sealed
		}
		j, err := client.Submit(ctx, job)
		if err != nil {
			return nil, nil, err
		}
		// Short-command fast path: wait up to 10s inline to save an agent turn.
		if !j.State.Terminal() {
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			done, werr := client.Wait(wctx, j.ID)
			cancel()
			if werr == nil {
				j = done
			}
		}
		res := jsonResult(j)
		if aliased {
			res.Content = append(res.Content, &mcp.TextContent{Text: model.GPUAliasNote})
		}
		return res, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "wait",
		Description: "Block until a submitted job finishes and return its exit code, machine, duration, peak RAM, and log tail. " + queueNeverVetoes,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in WaitInput) (*mcp.CallToolResult, any, error) {
		j, err := client.Wait(ctx, in.JobID)
		if err != nil {
			return nil, nil, err
		}
		logs, _ := client.Logs(ctx, in.JobID)
		out := map[string]any{
			"job":           j,
			"usage_summary": j.UsageSummary(),
			"sizing_hint":   j.SizingHint,
			"log_tail":      tailLines(logs, 60),
		}
		return jsonResult(out), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "protect",
		Description: "Attach the calling agent session to its own protected systemd scope in takt-agents.slice (Linux) so runaway jobs in takt-jobs.slice are always OOM-killed before your session. Idempotent no-op if already protected; reports native headroom/watchdog status on macOS and Windows.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, any, error) {
		res, err := protect.ProtectSelf(os.Getppid(), "")
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "status",
		Description: "Show Takt fleet status: machines (reserved vs real free RAM), running and queued jobs, submit-to-result p50/p90, and wasted machine-hours by cause. " + queueNeverVetoes,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, any, error) {
		st, err := client.Status(ctx)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(st), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "logs",
		Description: "Read the output log of a Takt job.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in LogsInput) (*mcp.CallToolResult, any, error) {
		logs, err := client.Logs(ctx, in.JobID)
		if err != nil {
			return nil, nil, err
		}
		n := in.Lines
		if n <= 0 {
			n = 100
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: tailLines(logs, n)}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "cancel",
		Description: "Cancel a queued or running Takt job (or all jobs in a group_id).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in CancelInput) (*mcp.CallToolResult, any, error) {
		if in.GroupID != "" {
			if err := client.CancelGroup(ctx, in.GroupID); err != nil {
				return nil, nil, err
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "cancelled group " + in.GroupID}},
			}, nil, nil
		}
		if err := client.Cancel(ctx, in.JobID); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "cancelled job " + in.JobID}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "sleep",
		Description: "Put a Takt machine to sleep (only one that reports it can be woken over the network, and only when it runs no jobs). Takt wakes it again for queued work, or call wake.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MachineInput) (*mcp.CallToolResult, any, error) {
		if err := client.Sleep(ctx, in.Machine); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Machine + " is going to sleep"}}}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "wake",
		Description: "Wake a sleeping Takt machine with a magic packet and wait (up to 3 minutes) until its worker is back.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MachineInput) (*mcp.CallToolResult, any, error) {
		took, err := client.Wake(ctx, in.Machine)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%s is awake (%s)", in.Machine, took.Round(time.Second))}}}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "machines",
		Description: "List registered Takt machines, their probed features, constraints, and live resources. A machine whose state is \"stopped\" (since paused_since) was taken out of use by a person: it runs nothing, and jobs only it can run wait. Never use it again yourself unless asked.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, any, error) {
		ms, err := client.Machines(ctx)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(ms), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "capabilities",
		Description: "What the fleet can run. Check it before submitting a job with special needs (darwin, xcode, windows, a GPU capability such as cuda, more cores or memory than usual). For each capability: available (machines that run it now; asleep ones Takt wakes), possible (machines that could after a change, with the reason and the command), unavailable (why no machine ever can), and the most cores, memory and GPU memory one job gets. " +
			"If a capability is unavailable, tell the user plainly that the fleet can't run that job and why; don't submit it. " +
			"If it is possible through a setting (the route has setting), you may turn it on with machine_setting. " +
			"If the route has ask_user (a machine not used for jobs, offline, waiting for login, or needing setup), only the person can change it: ask them, e.g. \"laptop could run this but isn't used for jobs; can you turn it on?\" (takt use-again laptop, or the dashboard's ⋯ menu → Run jobs here). Never use a machine again yourself.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, any, error) {
		caps, err := client.Capabilities(ctx)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(caps), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "machine_setting",
		Description: "Turn one of a machine's capability settings on or off: windows (run Windows jobs in VMs: an x86_64 machine, Linux with KVM or Windows with QEMU and the Hypervisor Platform; its first image takes about an hour and 25 GB), macos (run macOS jobs in VMs on a Mac) or linux_vm (run container jobs in a Mac's Linux VM). " +
			"Turn one on when a job needs it and the capabilities tool lists it as possible through that setting. Turn one off only when the user asked you to: off stops that kind of job there, and Windows off deletes the machine's Windows image. " +
			"Whether a machine runs jobs at all, Interactive and auto-sleep are the person's settings and aren't changed here. The coordinator logs the change as from MCP and this session.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in MachineSettingInput) (*mcp.CallToolResult, any, error) {
		key := coord.SettingKey(in.Setting)
		if key == "" {
			return nil, nil, fmt.Errorf("no setting %q: windows, macos or linux_vm (running jobs at all, Interactive and auto-sleep are the person's)", in.Setting)
		}
		if err := client.SetCapabilityFromMCP(ctx, in.Machine, key, in.On, sessionLabel(req)); err != nil {
			return nil, nil, err
		}
		state := "off"
		if in.On {
			state = "on"
		}
		text := fmt.Sprintf("%s %s for %s", in.Setting, state, in.Machine)
		if in.On {
			text += "; the machine gets ready by itself (an image download or build), and jobs that need it wait for it"
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})

	return srv
}

// resolveJob finds the takt.yml job a submit names, from work_dir (else
// the server's directory), and takes its priority unless one was given.
// A submit gives a command or a job, never both.
func resolveJob(in *SubmitInput) (*config.Job, error) {
	if in.Job == "" {
		if strings.TrimSpace(in.Command) == "" {
			return nil, fmt.Errorf("give a command, or job: the name of a job in the project's takt.yml")
		}
		return nil, nil
	}
	if in.Command != "" {
		return nil, fmt.Errorf("give command or job, not both (job %s runs the command takt.yml gives it)", in.Job)
	}
	dir := in.WorkDir
	if dir == "" {
		dir, _ = os.Getwd()
		in.WorkDir = dir
	}
	cfg, _, err := config.FindAndLoad(dir)
	if err != nil {
		return nil, err
	}
	j, ok := cfg.Job(in.Job)
	if !ok {
		if names := cfg.JobNames(); len(names) > 0 {
			return nil, fmt.Errorf("no job %q in takt.yml (jobs: %s)", in.Job, strings.Join(names, ", "))
		}
		return nil, fmt.Errorf("no job %q: %s has no takt.yml with jobs", in.Job, dir)
	}
	if in.Priority == "" {
		in.Priority = j.Priority
	}
	return &j, nil
}

func jsonResult(v any) *mcp.CallToolResult {
	b, _ := json.MarshalIndent(v, "", "  ")
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return s
	}
	return fmt.Sprintf("... (%d lines omitted)\n%s", len(lines)-n, strings.Join(lines[len(lines)-n:], "\n"))
}

func hasFeature(list []string, f string) bool {
	for _, x := range list {
		if x == f {
			return true
		}
	}
	return false
}
