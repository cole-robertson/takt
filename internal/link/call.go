package link

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// A Command is something the coordinator asks a worker to do, run inside
// the worker's own process. It reads its input from in, streams output (a
// job's log, an archive) to out, and returns a result for the coordinator,
// or nil.
type Command func(ctx context.Context, args []string, in io.Reader, out io.Writer) (any, error)

// Handler serves the coordinator's calls on a worker: args[0] names one of
// cmds, and nothing else runs. Output streams as the body; the result and
// the error follow as trailers, once the command is done.
func Handler(cmds map[string]Command) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/call" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var args []string
		if err := json.Unmarshal([]byte(r.Header.Get("X-Takt-Args")), &args); err != nil || len(args) == 0 {
			http.Error(w, "bad arguments", http.StatusBadRequest)
			return
		}
		cmd := cmds[args[0]]
		if cmd == nil {
			http.Error(w, "this worker doesn't run "+args[0], http.StatusForbidden)
			return
		}
		w.Header().Set("Trailer", "X-Takt-Result, X-Takt-Error")
		w.WriteHeader(http.StatusOK)
		out := &flushWriter{w: w}
		if f, ok := w.(http.Flusher); ok {
			out.f = f
		}
		result, err := cmd(r.Context(), args[1:], r.Body, out)
		if err != nil {
			w.Header().Set("X-Takt-Error", encodeTrailer([]byte(err.Error())))
			return
		}
		if result != nil {
			if raw, err := json.Marshal(result); err == nil {
				w.Header().Set("X-Takt-Result", encodeTrailer(raw))
			}
		}
	})
}

// Call runs a command on a connected worker: args[0] names it, in feeds it,
// its output streams to out, and its result is decoded into result (when
// not nil). The error is the command's own, or why it couldn't run.
func (h *Hub) Call(ctx context.Context, name string, args []string, in io.Reader, out io.Writer, result any) error {
	h.mu.Lock()
	cc := h.conns[name]
	h.mu.Unlock()
	if cc == nil {
		return ErrNotConnected
	}
	if in == nil {
		in = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://worker/call", in)
	if err != nil {
		return err
	}
	argsJSON, _ := json.Marshal(args)
	req.Header.Set("X-Takt-Args", string(argsJSON))
	resp, err := cc.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		// Only the command's name: its arguments can carry a join token.
		return fmt.Errorf("%s refused %q: %s", name, args[0], strings.TrimSpace(string(msg)))
	}
	if out == nil {
		out = io.Discard
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return fmt.Errorf("%s: output cut off: %w", name, err)
	}
	if msg, ok := decodeTrailer(resp.Trailer.Get("X-Takt-Error")); ok {
		return fmt.Errorf("%s %s: %s", name, args[0], msg)
	}
	if result == nil {
		return nil
	}
	raw, ok := decodeTrailer(resp.Trailer.Get("X-Takt-Result"))
	if !ok {
		return fmt.Errorf("%s %s: no result", name, args[0])
	}
	return json.Unmarshal(raw, result)
}

// Trailers are base64: a message or a result may hold newlines and other
// bytes a header can't.
func encodeTrailer(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func decodeTrailer(s string) ([]byte, bool) {
	if s == "" {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(s)
	return b, err == nil
}

type flushWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func (fw *flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}
