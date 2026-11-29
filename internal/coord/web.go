package coord

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

//go:embed dashboard.html
var dashboardHTML []byte

// DefaultWebAddr binds the live dashboard to localhost only by default.
const DefaultWebAddr = "127.0.0.1:7742"

// WebHandler returns the read-only HTTP handler for the live dashboard and SSE stream.
func (c *Coordinator) WebHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(dashboardHTML)
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		st, err := c.Status()
		writeJSON(w, st, err)
	})
	// Wake is the one thing the dashboard changes. It answers only this
	// machine, and only requests with a header a cross-site form or image
	// can't send, so another site open in the browser can't trigger it.
	mux.HandleFunc("POST /api/wake", func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() || r.Header.Get("X-Takt") != "1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"waking works only from this machine's dashboard"}`))
			return
		}
		var req struct {
			Machine string `json:"machine"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Machine == "" {
			http.Error(w, `{"error":"which machine?"}`, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
		defer cancel()
		took, err := c.Wake(ctx, req.Machine)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"machine": req.Machine, "seconds": int(took.Seconds())}, nil)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		send := func() bool {
			st, err := c.Status()
			if err != nil {
				return true
			}
			b, err := json.Marshal(st)
			if err != nil {
				return true
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return false
			}
			flusher.Flush()
			return true
		}

		if !send() {
			return
		}
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-c.stopCh:
				return
			case <-ticker.C:
				if !send() {
					return
				}
			}
		}
	})
	return mux
}

// ServeWeb starts the read-only live dashboard HTTP/SSE server on addr (local-only by default).
func (c *Coordinator) ServeWeb(ctx context.Context, addr string) error {
	if addr == "" {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: c.WebHandler()}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
