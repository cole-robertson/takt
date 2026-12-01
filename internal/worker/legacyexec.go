package worker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"takt.now/takt/internal/link"
)

// A coordinator of the build before 0.1.0's calls (37a220a and earlier)
// runs `takt worker <args>` on a worker over its link: POST /exec with the
// arguments in X-Takt-Args, stdin as the body, stdout streamed back, and
// the exit code and stderr as the trailers X-Takt-Exit and X-Takt-Stderr.
// A worker of this build answers those too, through its own calls, so the
// switch works in both directions for one release: a deploy's canary runs
// this build as a Windows VM's worker under the old coordinator, and a
// worker that updates before its coordinator restarts keeps working.
//
// Remove after 0.1.0, once no coordinator older than the calls is left.

// legacyExec serves the old coordinator's /exec with calls.
func legacyExec(calls map[string]link.Command) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args []string
		if err := json.Unmarshal([]byte(r.Header.Get("X-Takt-Args")), &args); err != nil || len(args) == 0 {
			http.Error(w, "bad arguments", http.StatusBadRequest)
			return
		}
		name, rest, format := legacyCall(args)
		cmd := calls[name]
		if cmd == nil {
			http.Error(w, "this worker doesn't run "+args[0], http.StatusForbidden)
			return
		}
		w.Header().Set("Trailer", "X-Takt-Exit, X-Takt-Stderr")
		w.WriteHeader(http.StatusOK)
		out := io.Writer(w)
		if f, ok := w.(http.Flusher); ok {
			out = flushingWriter{w, f}
		}
		var stderr bytes.Buffer
		res, err := cmd(r.Context(), rest, r.Body, out)
		code := format(res, err, out, &stderr)
		w.Header().Set("X-Takt-Exit", strconv.Itoa(code))
		w.Header().Set("X-Takt-Stderr", base64.StdEncoding.EncodeToString(stderr.Bytes()))
	})
}

type flushingWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw flushingWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	fw.f.Flush()
	return n, err
}

// legacyFormat writes a call's result the way the old command printed it,
// and returns its exit code.
type legacyFormat func(res any, err error, stdout, stderr io.Writer) int

// legacyCall maps an old `takt worker` command line to this build's call,
// its arguments, and how to answer.
func legacyCall(args []string) (string, []string, legacyFormat) {
	name, rest := args[0], args[1:]
	plain := func(res any, err error, stdout, stderr io.Writer) int {
		if err != nil {
			fmt.Fprintf(stderr, "takt worker %s: %v\n", name, err)
			return 1
		}
		switch v := res.(type) {
		case nil:
		case []string: // capabilities, interactive: what they applied, a line each
			for _, l := range v {
				fmt.Fprintln(stdout, l)
			}
		default:
			_ = json.NewEncoder(stdout).Encode(v)
		}
		return 0
	}
	switch name {
	case "probe": // probe [name] [ssh-host] [--fresh-power]
		var callArgs []string
		for _, a := range rest {
			if a == "--fresh-power" {
				callArgs = []string{"fresh"}
			}
		}
		return "probe", callArgs, plain
	case "receive-bundle": // receive-bundle <repo> <ref>: the ref is in the bundle
		if len(rest) > 1 {
			rest = rest[:1]
		}
		return "receive-bundle", rest, plain
	case "attach": // the result in a marker line on stderr, its exit code as the command's
		return "attach", rest, func(res any, err error, _, stderr io.Writer) int {
			r, ok := res.(ExecResult)
			if err != nil || !ok {
				return 130 // interrupted: the old coordinator attaches again
			}
			b, _ := json.Marshal(r)
			fmt.Fprintf(stderr, "\n__TAKT_RESULT__%s\n", b)
			return r.ExitCode
		}
	case "windows-image": // windows-image retry
		return "windows-image-retry", nil, plain
	case "windows-vm": // windows-vm start: its WinVMStarted line, and 3 or 4 for a failed setup
		return "windows-vm", rest, func(res any, err error, stdout, stderr io.Writer) int {
			if err != nil {
				fmt.Fprintf(stderr, "takt worker windows-vm: %v\n", err)
				return 1
			}
			s, ok := res.(WinVMStarted)
			if !ok {
				return 0 // stop
			}
			raw, _ := json.Marshal(struct {
				SetupSec float64 `json:"setup_sec,omitempty"`
			}{s.SetupSec})
			fmt.Fprintf(stderr, "takt-windows-vm-started: %s\n", raw)
			switch {
			case s.Err == "":
				return 0
			case s.SetupCached:
				fmt.Fprintf(stderr, "takt worker windows-vm start: %s\n", s.Err)
				return 4
			case s.SetupFailed:
				fmt.Fprintf(stderr, "takt worker windows-vm start: %s\n", s.Err)
				return 3
			}
			fmt.Fprintf(stderr, "takt worker windows-vm start: %s\n", strings.TrimSpace(s.Err))
			return 1
		}
	}
	// start, stop, reap, collect-artifacts, fetch-canary, sleep, send-wake,
	// stay-awake, capabilities, interactive: the same name and arguments.
	return name, rest, plain
}
