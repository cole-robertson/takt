//go:build !windows

package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// macOS jobs run like GitHub's hosted Mac runners: each in a fresh VM cloned
// from an image that has Xcode, deleted afterwards. The job's checkout is
// shared into the VM, so its results and artifacts land where the worker
// reads them. Apple allows two macOS VMs per Mac at a time.

// MacOSBaseImage is the image most macOS jobs run in: macOS with the
// command line tools and Homebrew (27 GB). MacOSXcodeImage adds Xcode and
// its simulators (71 GB) for jobs that ask for xcode or ios-simulator.
var (
	MacOSBaseImage  = "ghcr.io/cirruslabs/macos-tahoe-base:latest"
	MacOSXcodeImage = "ghcr.io/cirruslabs/macos-tahoe-xcode:latest"
)

// MaxMacVMs is how many macOS VMs Apple's licence lets one Mac run at once.
const MaxMacVMs = 2

const macVMShare = "/Volumes/My Shared Files/work"

// macVMReady says whether this Mac can run macOS jobs in VMs: Tart is
// installed and an image is downloaded.
func macVMReady() bool {
	return macImagePulled(MacOSBaseImage) || macImagePulled(MacOSXcodeImage)
}

func macImagePulled(image string) bool {
	if runtime.GOOS != "darwin" || tartBin() == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := tart(ctx, "list", "--source", "oci", "--quiet")
	if err != nil {
		return false
	}
	for _, l := range strings.Fields(out) {
		if l == image || strings.HasPrefix(l, strings.TrimSuffix(image, ":latest")+"@") {
			return true
		}
	}
	return false
}

// macImageFor picks the image a job runs in: Xcode's when it asks for
// Xcode or a simulator (or only that one is here), the base image otherwise.
func macImageFor(features []string) string {
	for _, f := range features {
		if f == "xcode" || f == "ios-simulator" {
			return MacOSXcodeImage
		}
	}
	if !macImagePulled(MacOSBaseImage) {
		return MacOSXcodeImage
	}
	return MacOSBaseImage
}

// runInMacVM runs a job's prepare step and command in a fresh macOS VM.
func runInMacVM(ctx context.Context, req ExecRequest, checkout string, out io.Writer) ExecResult {
	vm := fmt.Sprintf("takt-%s-r%d", sanitizeUnit(req.JobID), req.Attempt)
	start := time.Now()
	_, _ = tart(context.Background(), "delete", vm) // left by an earlier try of this attempt
	image := macImageFor(req.Features)
	markUsed(tartUseMarker(cacheRoot(), image))
	fmt.Fprintf(out, "takt: starting a macOS VM from %s\n", image)
	if _, err := tart(ctx, "clone", image, vm); err != nil {
		return ExecResult{ExitCode: 1, InfraError: "macOS VM: " + err.Error()}
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _ = tart(dctx, "stop", vm)
		_, _ = tart(dctx, "delete", vm)
	}()
	cpus, mem := req.Cores, req.MemMB
	if cpus < 2 {
		cpus = 2
	}
	if mem < 4096 {
		mem = 4096
	}
	if _, err := tart(ctx, "set", vm, "--cpu", fmt.Sprint(cpus), "--memory", fmt.Sprint(mem)); err != nil {
		return ExecResult{ExitCode: 1, InfraError: "macOS VM: " + err.Error()}
	}
	run := exec.Command(tartBin(), "run", "--no-graphics", "--dir=work:"+checkout, vm)
	if err := run.Start(); err != nil {
		return ExecResult{ExitCode: 1, InfraError: "macOS VM: " + err.Error()}
	}
	defer func() {
		_ = run.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { _ = run.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			_ = run.Process.Kill()
		}
	}()
	deadline := time.Now().Add(5 * time.Minute)
	for {
		ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := tart(ectx, "exec", vm, "true")
		cancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return ExecResult{ExitCode: 124, InfraError: "timeout"}
		}
		if time.Now().After(deadline) {
			return ExecResult{ExitCode: 1, InfraError: "macOS VM didn't boot within 5 minutes: " + err.Error()}
		}
		time.Sleep(2 * time.Second)
	}
	prepSec := time.Since(start).Seconds()
	fmt.Fprintf(out, "takt: running in a macOS VM (%d cores, %s)\n", cpus, formatMemCap(mem))

	dir := macVMShare
	if rel, err := filepath.Rel(checkout, req.WorkDir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		dir = macVMShare + "/" + filepath.ToSlash(rel)
	}
	script := macVMScript(req.Env, dir, req.PrepareCmd, req.Command)
	// The script goes on stdin so secrets never show in a process list.
	ex := exec.CommandContext(ctx, tartBin(), "exec", "-i", vm, "/bin/bash", "-l", "-s")
	ex.Stdin = strings.NewReader(script)
	ex.Stdout = out
	ex.Stderr = out
	err := ex.Run()
	res := ExecResult{PrepareSec: prepSec}
	if ctx.Err() == context.DeadlineExceeded {
		return ExecResult{ExitCode: 124, InfraError: "timeout", PrepareSec: prepSec}
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
			return res
		}
		res.ExitCode = 1
		res.InfraError = "macOS VM: " + err.Error()
	}
	return res
}

// macVMScript is what bash runs in a job's macOS VM: its environment, its
// directory, then prepare and the command (posixPrepared).
func macVMScript(env []string, dir, prepare, command string) string {
	var script strings.Builder
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && validEnvName(k) {
			fmt.Fprintf(&script, "export %s=%s\n", k, shellQuote(v))
		}
	}
	fmt.Fprintf(&script, "cd %s || exit 1\n", shellQuote(dir))
	if prepare != "" {
		fmt.Fprintf(&script, "echo %s\n", shellQuote("takt: preparing: "+prepare))
	}
	script.WriteString(posixPrepared(prepare, command) + "\n")
	return script.String()
}

func validEnvName(k string) bool {
	if k == "" {
		return false
	}
	for i, c := range k {
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ReapMacVMs deletes macOS job VMs of jobs reapable accepts: ones the
// coordinator no longer runs (a cancelled job's VM). Tests set it to nil.
var ReapMacVMs = func(reapable func(job string) bool) {
	if runtime.GOOS != "darwin" || tartBin() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := tart(ctx, "list", "--source", "local", "--quiet")
	if err != nil {
		return
	}
	for _, name := range strings.Fields(out) {
		rest, ok := strings.CutPrefix(name, "takt-")
		if !ok {
			continue
		}
		i := strings.LastIndex(rest, "-r")
		if i <= 0 || !reapable(rest[:i]) {
			continue
		}
		_, _ = tart(ctx, "stop", name)
		_, _ = tart(ctx, "delete", name)
	}
}
