package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/paths"
)

// JobRuntimeDir returns the per-job runtime directory on the worker where
// detached jobs store req.json (without secrets), output.log, pid, and result.json.
// It stays in the OS's own cache directory when TAKT_CACHE_DIR moves the
// big cache, so a running job is found again after the move; one started
// when every OS used ~/.cache/takt is found there.
func JobRuntimeDir(jobID string, attempt int) string {
	name := fmt.Sprintf("%s-r%d", sanitizeUnit(jobID), attempt)
	dir := filepath.Join(paths.DefaultCacheDir(), "jobs", name)
	if home, err := os.UserHomeDir(); err == nil {
		if old := filepath.Join(home, ".cache", "takt", "jobs", name); old != dir {
			if _, err := os.Stat(old); err == nil {
				return old
			}
		}
	}
	return dir
}

// AttemptKey names a job attempt the way its units and runtime directory do: "<job>-r<attempt>".
func AttemptKey(jobID string, attempt int) string {
	return fmt.Sprintf("%s-r%d", sanitizeUnit(jobID), attempt)
}

// AttemptFinished reports whether the attempt's runner wrote its result.
func AttemptFinished(jobID string, attempt int) bool {
	_, err := os.Stat(filepath.Join(JobRuntimeDir(jobID, attempt), "result.json"))
	return err == nil
}

// StartDetached persists the non-secret ExecRequest into JobRuntimeDir and
// spawns a detached `takt worker run-detached <dir>` process that survives
// SSH disconnects and coordinator restarts.
func StartDetached(req ExecRequest) error {
	dir := JobRuntimeDir(req.JobID, req.Attempt)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir job dir: %w", err)
	}
	sealed := req.SealedSecrets
	diskReq := req
	diskReq.SealedSecrets = "" // Never persist sealed secrets to disk.
	raw, err := json.Marshal(diskReq)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "req.json"), raw, 0o600); err != nil {
		return err
	}
	// Pre-create output.log so immediate attach finds it right away.
	f, err := os.OpenFile(filepath.Join(dir, "output.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	exe, err := workerExecutable()
	if req.CanaryVersion != "" {
		exe, err = canaryExecutable(req.CanaryVersion)
	}
	if err != nil {
		return err
	}
	return spawnDetachedRunner(exe, dir, req.JobID, req.Attempt, sealed)
}

// RunDetached executes a previously started job directory and writes result.json atomically.
func RunDetached(dir string) int {
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	raw, err := os.ReadFile(filepath.Join(dir, "req.json"))
	if err != nil {
		writeResultFile(dir, ExecResult{ExitCode: 1, InfraError: "read req.json: " + err.Error()})
		return 1
	}
	var req ExecRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeResultFile(dir, ExecResult{ExitCode: 1, InfraError: "parse req.json: " + err.Error()})
		return 1
	}
	if s := os.Getenv("TAKT_SEALED_SECRETS"); s != "" {
		req.SealedSecrets = s
		_ = os.Unsetenv("TAKT_SEALED_SECRETS")
	}

	logFile, err := os.OpenFile(filepath.Join(dir, "output.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		writeResultFile(dir, ExecResult{ExitCode: 1, InfraError: "open output.log: " + err.Error()})
		return 1
	}
	res := RunExec(context.Background(), req, logFile)
	_ = logFile.Sync()
	_ = logFile.Close()
	writeResultFile(dir, res)
	return res.ExitCode
}

func writeResultFile(dir string, res ExecResult) {
	b, _ := json.Marshal(res)
	tmp := filepath.Join(dir, "result.json.tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, "result.json"))
	}
}

// Attach streams output.log starting at byte offset until result.json appears
// or ctx is cancelled. Returns (res, true) on completion or (zero, false) if ctx was cancelled.
func Attach(ctx context.Context, jobID string, attempt int, offset int64, out io.Writer) (ExecResult, bool) {
	dir := JobRuntimeDir(jobID, attempt)
	logPath := filepath.Join(dir, "output.log")
	resPath := filepath.Join(dir, "result.json")

	pos := offset
	drainLog := func() {
		f, err := os.Open(logPath)
		if err != nil {
			return
		}
		defer f.Close()
		if pos > 0 {
			if _, err := f.Seek(pos, io.SeekStart); err != nil {
				return
			}
		}
		n, _ := io.Copy(out, f)
		pos += n
	}

	var deadSince time.Time
	hadReqFile := false
	if _, err := os.Stat(filepath.Join(dir, "req.json")); err == nil {
		hadReqFile = true
	}
	t := time.NewTicker(150 * time.Millisecond)
	defer t.Stop()
	for {
		drainLog()
		if raw, err := os.ReadFile(resPath); err == nil {
			drainLog()
			var res ExecResult
			if json.Unmarshal(raw, &res) == nil {
				return res, true
			}
		}
		if !isDetachedRunnerAlive(dir, jobID, attempt) {
			if deadSince.IsZero() {
				deadSince = time.Now()
			} else if time.Since(deadSince) > 2*time.Second {
				// Re-check result.json one last time before reporting lost.
				drainLog()
				if raw, err := os.ReadFile(resPath); err == nil {
					var res ExecResult
					if json.Unmarshal(raw, &res) == nil {
						return res, true
					}
				}
				if !hadReqFile {
					// Adopted legacy scope (started before detached runner existed): finished cleanly.
					return ExecResult{ExitCode: 0}, true
				}
				return ExecResult{ExitCode: 1, InfraError: "detached worker exited without result"}, true
			}
		} else {
			deadSince = time.Time{}
		}
		select {
		case <-ctx.Done():
			return ExecResult{}, false
		case <-t.C:
		}
	}
}

func readPIDFile(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}
