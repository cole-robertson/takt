package worker

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A probe used to run ps three times and vm_stat, memory_pressure, and
// netstat one after another. liveOutput runs each command once per probe and
// shares the result, and prefetchLive starts them together so they overlap.

const liveOutputTTL = 3 * time.Second

type liveResult struct {
	once sync.Once
	at   time.Time
	out  []byte
	err  error
}

var (
	liveMu    sync.Mutex
	liveCache = map[string]*liveResult{}
)

func liveOutput(name string, args ...string) ([]byte, error) {
	key := name + "\x00" + strings.Join(args, "\x00")
	liveMu.Lock()
	r := liveCache[key]
	if r != nil && !r.at.IsZero() && time.Since(r.at) > liveOutputTTL {
		r = nil
	}
	if r == nil {
		r = &liveResult{}
		liveCache[key] = r
	}
	liveMu.Unlock()
	r.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		r.out, r.err = exec.CommandContext(ctx, name, args...).Output()
		liveMu.Lock()
		r.at = time.Now()
		liveMu.Unlock()
	})
	return r.out, r.err
}

// prefetchLive starts every given command in the background; later
// liveOutput calls for the same command wait for that run instead of
// starting another.
func prefetchLive(cmds [][]string) {
	for _, c := range cmds {
		c := c
		go func() { _, _ = liveOutput(c[0], c[1:]...) }()
	}
}

type psRow struct {
	CPUPct float64
	RSSKB  int64
	Comm   string
}

var psSnapshotArgs = []string{"-A", "-o", "%cpu=,rss=,comm="}

// psSnapshot lists every process's CPU percent, RSS, and command name from one ps call.
func psSnapshot() ([]psRow, error) {
	out, err := liveOutput("ps", psSnapshotArgs...)
	if err != nil {
		return nil, err
	}
	return parsePSSnapshot(string(out)), nil
}

func parsePSSnapshot(out string) []psRow {
	var rows []psRow
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		cpu, err1 := strconv.ParseFloat(fields[0], 64)
		rss, err2 := strconv.ParseInt(fields[1], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		rows = append(rows, psRow{CPUPct: cpu, RSSKB: rss, Comm: strings.Join(fields[2:], " ")})
	}
	return rows
}
