package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// A coordinator from before the calls runs `takt worker <args>` over
// /exec; this build answers through its calls, as the old commands did.
func TestLegacyExecAnswersTheOldCoordinator(t *testing.T) {
	var got [][]string
	calls := map[string]link.Command{
		"receive-bundle": func(_ context.Context, args []string, in io.Reader, _ io.Writer) (any, error) {
			b, _ := io.ReadAll(in)
			got = append(got, append(args, string(b)))
			return nil, nil
		},
		"attach": func(_ context.Context, _ []string, _ io.Reader, out io.Writer) (any, error) {
			_, _ = io.WriteString(out, "job output\n")
			return ExecResult{ExitCode: 3, PeakMemMB: 12}, nil
		},
		"probe": func(_ context.Context, args []string, _ io.Reader, _ io.Writer) (any, error) {
			got = append(got, append([]string{"probe"}, args...))
			return model.Machine{Name: "win-1", OS: "windows"}, nil
		},
	}
	srv := httptest.NewServer(legacyExec(calls))
	defer srv.Close()
	exec := func(args []string, body string) (string, string, string) {
		a, _ := json.Marshal(args)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/exec", strings.NewReader(body))
		req.Header.Set("X-Takt-Args", string(a))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		stderr, _ := base64.StdEncoding.DecodeString(resp.Trailer.Get("X-Takt-Stderr"))
		return string(out), string(stderr), resp.Trailer.Get("X-Takt-Exit")
	}

	if _, _, code := exec([]string{"receive-bundle", "repo1", "refs/takt/snap-1"}, "BUNDLE"); code != "0" || len(got) != 1 || strings.Join(got[0], " ") != "repo1 BUNDLE" {
		t.Fatalf("receive-bundle: exit %s, %q", code, got)
	}
	out, stderr, code := exec([]string{"attach", "j", "0", "0"}, "")
	if out != "job output\n" || code != "3" || !strings.Contains(stderr, `__TAKT_RESULT__{"exit_code":3,"peak_mem_mb":12`) {
		t.Fatalf("attach: %q %q exit %s", out, stderr, code)
	}
	out, _, code = exec([]string{"probe", "win-1", "", "--fresh-power"}, "")
	var m model.Machine
	if code != "0" || json.Unmarshal([]byte(out), &m) != nil || m.Name != "win-1" || strings.Join(got[1], " ") != "probe fresh" {
		t.Fatalf("probe: %q exit %s, %q", out, code, got)
	}
}
