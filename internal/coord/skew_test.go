package coord

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"takt.now/takt/internal/model"
)

// A coordinator that doesn't know a field this takt sends (an older
// build) answers with a decode error: that is version skew, said with both
// versions and what to do, and a refusal, never "unreachable", so takt run
// never runs the job in place over it.
func TestUnknownFieldIsVersionSkew(t *testing.T) {
	stateDir := socketDir(t)
	c, err := New(Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)

	client := NewClient(stateDir)
	// What a newer takt sends: a job with a field this coordinator lacks.
	err = client.doJSON(ctx, "POST", "/submit", map[string]any{"command": "true", "submitter_pidx": 1}, nil)
	var skew *SkewError
	if !errors.As(err, &skew) {
		t.Fatalf("not skew: %v", err)
	}
	if Unreachable(err) {
		t.Fatalf("skew read as unreachable: %v", err)
	}
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("skew is a refusal: %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"version skew", `"submitter_pidx"`, "this takt is " + model.BuildVersion, "nothing ran", "Never run the work in your session"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "takt.service") || strings.Contains(msg, "unreachable") {
		t.Errorf("tells an agent to touch services, or calls it unreachable: %q", msg)
	}

	// An endpoint an older coordinator doesn't have is skew too, when the
	// versions differ; an ordinary refusal stays one.
	if s := skewOf(&RefusedError{Method: "GET", Path: "/capabilities", Status: 404, Msg: "404 page not found"}, "0.0.1"); s == nil || !strings.Contains(s.Error(), "GET /capabilities") || !strings.Contains(s.Error(), "runs 0.0.1") {
		t.Errorf("missing endpoint: %v", s)
	}
	if s := skewOf(&RefusedError{Method: "GET", Path: "/jobs/x/logs", Status: 404, Msg: "not found"}, "0.0.1"); s != nil {
		t.Errorf("a missing job is no skew: %v", s)
	}
	if s := skewOf(&RefusedError{Method: "POST", Path: "/submit", Status: 409, Msg: "no machine can run it"}, "0.0.1"); s != nil {
		t.Errorf("a refusal is no skew: %v", s)
	}
}
