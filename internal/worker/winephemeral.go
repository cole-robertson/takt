//go:build !windows

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/secrets"
)

// By default a Windows job runs on a Takt worker of its own inside its VM,
// like GitHub's ephemeral runners: the coordinator mints a token good for
// that one job, the KVM host boots a fresh VM with a join disc (the
// coordinator's Windows build of takt, and how to reach the coordinator),
// the VM's boot task starts that worker, it dials in as a machine of its
// own, the coordinator runs the job there the way it runs any job (ship the
// checkout, start, attach, collect artifacts), and then the host destroys
// the VM and the coordinator forgets the machine. So every Windows job runs
// Takt's own Windows code. The host's SSH runner (winvm.go) is the fallback
// for a coordinator without a Windows build.

// StartWindowsVM boots the VM for a Windows job, with its join disc: from
// the project's own image when its takt.yml declares one, built here first
// when it isn't yet (winproject.go). A *WinSetupError means the project's
// setup failed.
func StartWindowsVM(ctx context.Context, spec WinVMStart, log io.Writer) (WinVMStarted, error) {
	var started WinVMStarted
	if !windowsVMsWanted() {
		return started, errors.New("Windows VMs run only on Linux x86_64 machines with KVM")
	}
	dir := windowsImageDir()
	img := currentWindowsImage(dir)
	if !img.usable() {
		return started, errors.New("this machine's Windows image isn't ready")
	}
	markUsed(filepath.Join(dir, "last-used"))
	from := "the image built " + img.BuiltAt.Local().Format("2 Jan")
	// The job's runtime directory names its coordinator, as a runner's
	// does: the reaper destroys its VMs (the setup VM building the
	// project's image too) only for that coordinator.
	rt := JobRuntimeDir(spec.JobID, spec.Attempt)
	if err := os.MkdirAll(rt, 0o700); err != nil {
		return started, err
	}
	owner, _ := json.Marshal(map[string]any{"job_id": spec.JobID, "attempt": spec.Attempt, "owner": spec.Owner, "windows_vm": true})
	if err := os.WriteFile(filepath.Join(rt, "req.json"), owner, 0o600); err != nil {
		return started, err
	}
	if spec.Declared() {
		host := spec.Host
		if host == "" {
			host = tidyMachineName()
		}
		pimg, sec, err := ensureWinProjectImage(ctx, dir, *img, winProjectSpec{Project: spec.Project, Setup: spec.Setup, Env: spec.Env, Host: host, Cores: spec.Cores, MemMB: spec.MemMB, Fresh: spec.SetupFresh, JobID: spec.JobID, Attempt: spec.Attempt}, log)
		started.SetupSec = sec
		if err != nil {
			_ = os.RemoveAll(rt)
			return started, err
		}
		img = &pimg
		from = "the Windows image for " + spec.Project
	}
	err := startJobVM(ctx, spec, dir, *img, from, log)
	if err != nil {
		_ = os.RemoveAll(rt)
	}
	return started, err
}

// startJobVM boots a job's VM from img with its join disc.
func startJobVM(ctx context.Context, spec WinVMStart, dir string, img winImage, from string, log io.Writer) error {
	if spec.Cores < 2 {
		spec.Cores = 2
	}
	if spec.MemMB < 4096 {
		spec.MemMB = 4096 // Windows 11 needs 4 GB
	}
	name := winJobDomain(spec.JobID, spec.Attempt)
	jobsDir := filepath.Join(dir, "jobs")
	if err := os.MkdirAll(jobsDir, 0o700); err != nil {
		return err
	}
	vmDir := filepath.Join(jobsDir, name)
	stage := vmDir + "-join"
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	exe := filepath.Join(stage, "takt.exe")
	if spec.BinaryPath != "" {
		if err := copyVMFile(spec.BinaryPath, exe); err != nil {
			return fmt.Errorf("the Windows build: %w", err)
		}
	} else if err := fetchWindowsBinary(ctx, exe); err != nil {
		return fmt.Errorf("the Windows build from the coordinator: %w", err)
	}
	key, err := os.ReadFile(secrets.DefaultWorkerKeyPath())
	if err != nil {
		if _, kerr := secrets.EnsureWorkerKey(""); kerr == nil {
			key, err = os.ReadFile(secrets.DefaultWorkerKeyPath())
		}
		if err != nil {
			return fmt.Errorf("this worker's key: %w", err)
		}
	}
	join, _ := json.Marshal(WinJoin{Machine: spec.Machine, URLs: spec.URLs, Pin: spec.Pin, Token: spec.Token, WorkerKey: string(key)})
	disc := winJoinDisc(vmDir)
	f, err := os.OpenFile(disc, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	err = writeISO(f, "TAKTJOIN", []isoFile{{Name: "TAKTJOIN.JSON", Data: join}, {Name: "TAKT.EXE", Path: exe}}, time.Now())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("join disc: %w", err)
	}
	fmt.Fprintf(log, "takt: starting a Windows VM (%d cores, %s) from %s\n", spec.Cores, formatMemCap(spec.MemMB), from)
	prepareJobSlices(spec.Interactive)
	if _, err := startWinVM(ctx, img, name, vmDir, spec.Cores, spec.MemMB, []string{disc}); err != nil {
		_ = os.Remove(disc)
		return err
	}
	return nil
}

func winJoinDisc(vmDir string) string { return vmDir + "-join.iso" }

// StopWindowsVM destroys a Windows job's VM and deletes its disks.
func StopWindowsVM(jobID string, attempt int) {
	name := winJobDomain(jobID, attempt)
	vmDir := filepath.Join(windowsImageDir(), "jobs", name)
	(&winVM{name: name, dir: vmDir}).stop()
	stopSetupVM(jobID, attempt) // the attempt may have ended while building its project's image
	_ = os.RemoveAll(JobRuntimeDir(jobID, attempt))
}

// fetchWindowsBinary downloads the coordinator's Windows build to dst over
// this worker's link, trusted by the pinned key.
func fetchWindowsBinary(ctx context.Context, dst string) error {
	cfg, err := loadLinkConfig()
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{
		TLSClientConfig: link.TLSConfigPinned(cfg.Pin),
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, link.Network(addr), link.ResolveLocal(ctx, addr))
		},
	}}
	var lastErr error
	for _, u := range cfg.Addresses() {
		req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(u, "/")+"/bin/"+WindowsBinary, nil)
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err == nil {
			_, err = io.Copy(f, resp.Body)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
		resp.Body.Close()
		return err
	}
	return lastErr
}

// runWindowsVMCLI is `takt worker windows-vm start` (the spec on stdin) and
// `takt worker windows-vm stop <job> <attempt>`, which the coordinator runs.
func runWindowsVMCLI(args []string) int {
	switch {
	case len(args) == 1 && args[0] == "start":
		var spec WinVMStart
		if err := json.NewDecoder(os.Stdin).Decode(&spec); err != nil {
			fmt.Fprintln(os.Stderr, "takt worker windows-vm start: the spec on stdin:", err)
			return 2
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute+WinSetupBudget(spec))
		defer cancel()
		started, err := StartWindowsVM(ctx, spec, os.Stdout)
		raw, _ := json.Marshal(started)
		fmt.Fprintf(os.Stderr, "%s%s\n", WinVMStartedPrefix, raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "takt worker windows-vm start:", err)
			var se *WinSetupError
			if errors.As(err, &se) {
				if se.Cached {
					return WinSetupCachedExitCode
				}
				return WinSetupExitCode
			}
			return 1
		}
		return 0
	case len(args) == 3 && args[0] == "stop":
		var attempt int
		fmt.Sscan(args[2], &attempt)
		StopWindowsVM(args[1], attempt)
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: takt worker windows-vm <start|stop JOB ATTEMPT>")
	return 2
}
