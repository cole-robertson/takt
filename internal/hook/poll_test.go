package hook

import (
	"strings"
	"testing"
)

// Agents polled Takt jobs with sleep loops despite the skill and the
// harness saying not to. The hook denies a loop that waits on a job and
// points at takt wait.
func TestPollingLoopsOnTaktJobsAreDenied(t *testing.T) {
	for cmd, id := range map[string]string{
		`for i in $(seq 1 17); do takt logs 20261129-161226-144a3d8b 2>&1 | grep -q "test result" && break; sleep 10; done`:              "20261129-161226-144a3d8b",
		`timeout 595 bash -c 'until takt logs 20261129-083832-0937a953 | grep -q "Tests: System \(passed\|failed\)"; do sleep 30; done'`: "20261129-083832-0937a953",
		`until ! takt status 2>/dev/null | grep -q 20261129-030000-0702fe08; do sleep 20; done; echo finished`:                           "20261129-030000-0702fe08",
		`for i in $(seq 1 115); do grep -qE "^takt: 2.*(done|failed) " /tmp/claude-1000/x/tasks/b82c.output && break; sleep 5; done`:     "",
		"while true; do\n  if grep -q 'takt: .* done' out.log; then break; fi\n  sleep 30\ndone":                                         "",
	} {
		f := Check(cmd, nil)
		if f == nil || !f.Poll || f.JobID != id {
			t.Errorf("%q: %+v", cmd, f)
			continue
		}
		r := Reason(f, "app")
		want := "takt wait <job id>"
		if id != "" {
			want = "takt wait " + id
		}
		if !strings.Contains(r, want) || !strings.Contains(r, "background command") {
			t.Errorf("%q: reason %s", cmd, r)
		}
	}
	for _, cmd := range []string{
		`until curl -sf localhost:3000/up; do sleep 2; done`,
		`while true; do takt status --json > status.json; sleep 30; done`,
		`takt wait 20261129-161226-144a3d8b`,
		`sleep 5; takt logs 20261129-161226-144a3d8b | tail`,
		`for f in a b; do echo "takt: $f"; sleep 1; done`,
	} {
		if f := Check(cmd, nil); f != nil {
			t.Errorf("%q: denied as %s", cmd, f.Kind)
		}
	}
}
