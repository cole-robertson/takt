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
		`until ! takt status 2>/dev/null | grep -q 20261129-030000-0702fe08; do sleep 20; done; echo finished`:                       "20261129-030000-0702fe08",
		`for i in $(seq 1 115); do grep -qE "^takt: 2.*(done|failed) " /tmp/claude-1000/x/tasks/b82c.output && break; sleep 5; done`: "",
		"while true; do\n  if grep -q 'takt: .* done' out.log; then break; fi\n  sleep 30\ndone":                                     "",
	} {
		f := Check(cmd, nil)
		if f == nil || !f.Poll || f.ForLine || f.JobID != id {
			t.Errorf("%q: %+v", cmd, f)
			continue
		}
		r := Reason(f, "app")
		want := "takt wait <job id>"
		if id != "" {
			want = "takt wait " + id
		}
		if !strings.Contains(r, want) || !strings.Contains(r, "background command") || strings.Contains(r, "--until") {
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

// A loop that greps a job's log for a line (a dev server's ready line)
// is still denied, and pointed at takt logs --until with its pattern,
// turned into the regular expression --until takes.
func TestLoopsWaitingForALogLinePointAtUntil(t *testing.T) {
	for cmd, want := range map[string]string{
		`until takt logs 20261203-101500-0a1b2c3d | grep -q 'Listening on'; do sleep 2; done`:                                            `takt logs 20261203-101500-0a1b2c3d --until 'Listening on'`,
		`for i in $(seq 1 17); do takt logs 20261129-161226-144a3d8b 2>&1 | grep -q "test result" && break; sleep 10; done`:              `takt logs 20261129-161226-144a3d8b --until 'test result'`,
		`timeout 595 bash -c 'until takt logs 20261129-083832-0937a953 | grep -q "Tests: System \(passed\|failed\)"; do sleep 30; done'`: `takt logs 20261129-083832-0937a953 --until 'Tests: System (passed|failed)'`,
		`while ! takt logs 20261203-101500-0a1b2c3d | grep -qiF "ready (1.2s)"; do sleep 1; done`:                                        `takt logs 20261203-101500-0a1b2c3d --until '(?i)ready \(1\.2s\)'`,
		`until takt logs 20261203-101500-0a1b2c3d | grep -Eq "it's up|ready"; do sleep 1; done`:                                          `takt logs 20261203-101500-0a1b2c3d --until 'it'\''s up|ready'`,
		`until takt logs 20261203-101500-0a1b2c3d | grep -q "$READY"; do sleep 1; done`:                                                  `takt logs 20261203-101500-0a1b2c3d --until '<regex>'`,
	} {
		f := Check(cmd, nil)
		if f == nil || !f.Poll || !f.ForLine {
			t.Errorf("%q: %+v", cmd, f)
			continue
		}
		r := Reason(f, "app")
		if !strings.Contains(r, "`"+want+"`") || !strings.Contains(r, "takt wait "+f.JobID) || strings.Contains(r, "—") {
			t.Errorf("%q: reason %s", cmd, r)
		}
	}
}

func TestBasicToExtended(t *testing.T) {
	for in, want := range map[string]string{
		`a\(b\|c\)`:  `a(b|c)`,
		`(x)+`:       `\(x\)\+`,
		`x\{2\}\.y`:  `x{2}\.y`,
		`^Listening`: `^Listening`,
	} {
		if got := basicToExtended(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
