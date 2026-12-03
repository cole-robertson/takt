package worker

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A job can sit at its memory cap for good without the kernel killing
// anything: twelve test workers in a 2 GB container each get a page back
// just as another loses one, and the suite crawls on for as long as its
// timeout lets it. Nothing is killed, so nothing showed as a cap hit. Its
// cgroup tells: memory.events' max (each time it reached its cap and had
// to reclaim) keeps climbing, and its own memory.pressure says its
// processes spend much of their time waiting for memory. Held for a
// while, that is a job stuck at its cap: Takt says so in its log, stops
// it, and treats it as a cap hit (retried once with more memory, its run
// recorded at the cap for sizing).

var (
	// capStallPSI is the job's own memory pressure (some avg60, %) that
	// counts as stalling.
	capStallPSI = 20.0
	// capStallFor is how long it must stall at its cap to be stuck.
	capStallFor = 2 * time.Minute
	// capStallMaxPerSec is how fast memory.events' max must climb over
	// that time: a build reclaiming its page cache at the cap reaches it
	// now and then; a job stuck there, thousands of times a second.
	capStallMaxPerSec = 10.0
	// capStallCheck is how often the pressure is read.
	capStallCheck = 5 * time.Second
)

// capStall watches one job for being stuck at its memory cap.
type capStall struct {
	jobID   string
	memMB   int
	askedMB int
	origin  string // how it got its cap: MemDefault, MemAsked, MemLearned, "" unknown
	kill    func() // stops the job

	since     time.Time // when this stretch of stalling began (zero: not stalling)
	maxAt     int64     // memory.events max then
	lastCheck time.Time
	stuck     bool
	psi60     float64
	stalled   time.Duration
}

// How a job got its memory cap (ExecRequest.MemOrigin).
const (
	MemDefault = "default" // it asked for none, and Takt had no runs to size it from
	MemLearned = "learned" // it asked for none; Takt sized it from earlier runs
	MemAsked   = "asked"   // it asked with --mem
)

// newCapStall watches a job capped at memMB; nil when it has no cap.
func newCapStall(req ExecRequest, kill func()) *capStall {
	if req.MemMB <= 0 || kill == nil {
		return nil
	}
	return &capStall{jobID: req.JobID, memMB: req.MemMB, askedMB: req.MemAskedMB, origin: req.MemOrigin, kill: kill}
}

// readMemEvent reads one counter from a cgroup's memory.events.
func readMemEvent(dir, name string) (int64, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "memory.events"))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == name {
			n, err := strconv.ParseInt(f[1], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// check reads the job's cgroup at dir and says whether it has just been
// found stuck at its cap.
func (s *capStall) check(dir string, now time.Time) bool {
	if s == nil || s.stuck || dir == "" || now.Sub(s.lastCheck) < capStallCheck {
		return false
	}
	s.lastCheck = now
	_, avg60, okPSI := readPSI(filepath.Join(dir, "memory.pressure"))
	maxEvents, okMax := readMemEvent(dir, "max")
	if !okPSI || !okMax || avg60 < capStallPSI {
		s.since = time.Time{}
		return false
	}
	if s.since.IsZero() {
		s.since, s.maxAt = now, maxEvents
		return false
	}
	held := now.Sub(s.since)
	if held < capStallFor || float64(maxEvents-s.maxAt) < capStallMaxPerSec*held.Seconds() {
		return false
	}
	s.stuck, s.psi60, s.stalled = true, avg60, held
	return true
}

// gbText writes megabytes as people say them: "2 GB", "1.5 GB", "512 MB".
func gbText(mb int) string {
	switch {
	case mb >= 1024 && mb%1024 == 0:
		return fmt.Sprintf("%d GB", mb/1024)
	case mb >= 1024:
		return fmt.Sprintf("%.1f GB", float64(mb)/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}

// suggestMemMB is what to ask for after a job outgrew capMB: half again,
// rounded up to 512 MB, as the coordinator's retry gives it.
func suggestMemMB(capMB int) int {
	bumped := ((capMB*3/2 + 511) / 512) * 512
	return max(bumped, capMB+512)
}

// origin says how the job got its cap, so an agent learns to pass --mem:
// "it asked for no --mem, so it got the 2 GB default".
func (s *capStall) originText() string {
	switch s.origin {
	case MemDefault:
		return fmt.Sprintf("it asked for no --mem, so it got the %s default", gbText(s.memMB))
	case MemLearned:
		return "it asked for no --mem, so Takt sized it from its earlier runs"
	case MemAsked:
		if s.askedMB > 0 && s.askedMB != s.memMB {
			return fmt.Sprintf("it asked %s and got %s", formatMemCap(s.askedMB), formatMemCap(s.memMB))
		}
		return "it asked " + formatMemCap(s.memMB)
	}
	return ""
}

// logLine is what the job's log says when it is found stuck.
func (s *capStall) logLine() string {
	capText := formatMemCap(s.memMB)
	why := ""
	if o := s.originText(); o != "" {
		why = " (" + o + ")"
	}
	return fmt.Sprintf("takt: this job is stuck at its %s memory cap%s: for %s its processes waited for memory %.0f%% of the time, reclaiming at the cap with none killed. Takt stops it and treats it as a cap hit; ask --mem %s",
		capText, why, s.stalled.Round(time.Second), s.psi60, formatMemCap(suggestMemMB(s.memMB)))
}

// failReason is the job's result: a cap hit ("killed: memory cap ..."),
// which the coordinator retries once with more memory and records at the
// cap for sizing.
func (s *capStall) failReason() string {
	parts := []string{"stuck at it, none killed"}
	if o := s.originText(); o != "" {
		parts = append(parts, o)
	}
	parts = append(parts, "ask --mem "+formatMemCap(suggestMemMB(s.memMB)))
	return fmt.Sprintf("killed: memory cap %s reached (%s)", formatMemCap(s.memMB), strings.Join(parts, "; "))
}

// found is called once, when check finds the job stuck: it says so in the
// job's log and stops the job.
func (s *capStall) found(out io.Writer) {
	if out != nil {
		fmt.Fprintf(out, "\n%s\n", s.logLine())
	}
	s.kill()
}

// settleCapStall makes the result of a job Takt stopped stuck at its cap a
// cap hit, whatever its stopped processes exited with.
func settleCapStall(res *ExecResult, s *capStall) {
	if s == nil || !s.stuck {
		return
	}
	res.ExitCode = 137
	res.InfraError = ""
	if res.PeakMemMB < s.memMB {
		res.PeakMemMB = s.memMB
	}
	res.FailReason = s.failReason()
}
