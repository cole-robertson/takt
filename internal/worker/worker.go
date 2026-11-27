package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/model"
)

// ExecRequest is passed to `takt worker exec` as JSON on stdin or in-process.
type ExecRequest struct {
	JobID      string         `json:"job_id"`
	Attempt    int            `json:"attempt,omitempty"`
	Command    string         `json:"command"`
	WorkDir    string         `json:"work_dir,omitempty"`
	Cores      int            `json:"cores"`
	MemMB      int            `json:"mem_mb"`
	Priority   model.Priority `json:"priority"`
	TimeoutSec int            `json:"timeout_sec,omitempty"`
	Env        []string       `json:"env,omitempty"`
}

// ExecResult is the final status of a worker execution.
type ExecResult struct {
	ExitCode   int    `json:"exit_code"`
	PeakMemMB  int    `json:"peak_mem_mb"`
	InfraError string `json:"infra_error,omitempty"`
}

// Probe collects live machine specs, free memory, PSI, GPUs, and features.
func Probe(name, sshHost string) model.Machine {
	if name == "" {
		h, _ := os.Hostname()
		name = strings.Split(h, ".")[0]
	}
	m := model.Machine{
		Name:        name,
		SSHHost:     sshHost,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Cores:       runtime.NumCPU(),
		Online:      true,
		LastProbeAt: time.Now(),
	}
	m.MemTotalMB, m.MemAvailMB, m.MemPSI = probeMemory()
	m.FreeDiskGB = probeFreeDiskGB()
	m.GPUs = probeGPUs()
	m.Features = probeFeatures()
	if sshHost == "local" {
		m.Features = append(m.Features, "local")
	}
	return m
}

func probeGPUs() []model.GPU {
	out, err := exec.Command("nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	var gpus []model.GPU
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		mem, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
		gpus = append(gpus, model.GPU{
			Vendor: "nvidia",
			Model:  strings.TrimSpace(parts[0]),
			MemMB:  mem,
		})
	}
	return gpus
}

func sanitizeUnit(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// RunCLI handles `takt worker <probe|exec|freeze|thaw|stop>`.
func RunCLI(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: takt worker <probe|exec|freeze|thaw|stop>")
		return 2
	}
	switch args[0] {
	case "probe":
		name, host := "", ""
		if len(args) > 1 {
			name = args[1]
		}
		if len(args) > 2 {
			host = args[2]
		}
		m := Probe(name, host)
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(m)
		return 0
	case "exec":
		var req ExecRequest
		var raw []byte
		var err error
		if len(args) >= 3 && args[1] == "--b64" {
			raw, err = base64.StdEncoding.DecodeString(args[2])
		} else {
			raw, err = io.ReadAll(os.Stdin)
		}
		raw = bytes.TrimPrefix(bytes.TrimSpace(raw), []byte{0xEF, 0xBB, 0xBF})
		if err != nil || json.Unmarshal(raw, &req) != nil {
			fmt.Fprintln(os.Stderr, "worker exec: invalid JSON request on stdin")
			return 2
		}
		res := Exec(context.Background(), req, os.Stdout)
		b, _ := json.Marshal(res)
		fmt.Fprintf(os.Stderr, "\n__TAKT_RESULT__%s\n", string(b))
		return res.ExitCode
	case "freeze":
		if len(args) < 2 || Freeze(args[1]) != nil {
			return 1
		}
		return 0
	case "thaw":
		if len(args) < 2 || Thaw(args[1]) != nil {
			return 1
		}
		return 0
	case "stop":
		if len(args) < 2 || Stop(args[1]) != nil {
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "worker: unknown subcommand %q\n", args[0])
		return 2
	}
}

// ParseResultMarker extracts ExecResult from stderr emitted by `takt worker exec`.
func ParseResultMarker(stderr string) (ExecResult, bool) {
	sc := bufio.NewScanner(strings.NewReader(stderr))
	var last string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "__TAKT_RESULT__") {
			last = strings.TrimPrefix(line, "__TAKT_RESULT__")
		}
	}
	if last == "" {
		return ExecResult{}, false
	}
	var res ExecResult
	if err := json.Unmarshal([]byte(last), &res); err != nil {
		return ExecResult{}, false
	}
	return res, true
}
