package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// saidFor is how long a session remembers it was told something.
const saidFor = 24 * time.Hour

// sessionKey names the agent session this takt runs in, the same for every
// command it runs: TAKT_SESSION when set, else the coding agent process
// among its ancestors (with its start time, so a reused pid is another
// session). "" outside an agent: a person at a terminal is told each time.
func sessionKey() string {
	if s := os.Getenv("TAKT_SESSION"); s != "" {
		return "session " + s
	}
	if _, pid := agentAncestor(); pid > 0 {
		return fmt.Sprintf("agent %d %s", pid, processStart(pid))
	}
	return ""
}

// processStart is the start time /proc gives pid, in clock ticks since
// boot, or "" where there is none.
func processStart(pid int) string {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	s := string(stat)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return ""
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

// firstInSession says whether line is new to the session key names: it
// marks it said under dir, and answers true when no mark of it younger
// than saidFor was there. Without a key or a dir, every time is the first.
func firstInSession(dir, key, line string, now time.Time) bool {
	if key == "" || dir == "" {
		return true
	}
	sum := sha256.Sum256([]byte(key + "\n" + line))
	mark := filepath.Join(dir, hex.EncodeToString(sum[:12]))
	if st, err := os.Stat(mark); err == nil && now.Sub(st.ModTime()) < saidFor {
		return false
	}
	if err := os.MkdirAll(dir, 0o700); err == nil {
		_ = os.WriteFile(mark, nil, 0o600)
	}
	return true
}

// saidDir is where firstInSession keeps its marks: the user's cache.
func saidDir() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cache, "takt", "said")
}

// sayOncePerSession prints line on stderr unless this agent session was
// told it already: the version skew during a deploy, which every takt
// command it runs would otherwise repeat.
func sayOncePerSession(line string) {
	if firstInSession(saidDir(), sessionKey(), line, time.Now()) {
		fmt.Fprintln(os.Stderr, line)
	}
}
