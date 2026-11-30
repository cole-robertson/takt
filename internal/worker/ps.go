package worker

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// output runs a probe's command, bounded so a hung tool never holds up a
// heartbeat.
func output(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

type psRow struct {
	CPUPct float64
	RSSKB  int64
	Comm   string
}

// psSnapshot lists every process's CPU percent, RSS, and command name from one ps call.
func psSnapshot() ([]psRow, error) {
	out, err := output("ps", "-A", "-o", "%cpu=,rss=,comm=")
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
