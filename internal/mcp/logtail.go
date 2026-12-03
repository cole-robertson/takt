package mcpserver

import (
	"fmt"
	"strings"
)

// A job's log holds what Takt did before its command (pulling or building
// its project's image, booting a VM) and then the command's own output.
// An agent reading the end of a short suite's log got apt and bundle lines
// from the image build instead of its test results, so log_tail is the
// command's output: from the line Takt writes as the command starts
// ("takt: running in <image> ..."). A log that has no such line yet is
// still getting ready: its build shows as one line, with its last few.

// commandStarts opens the line Takt writes just before a job's command.
const commandStarts = "takt: running in "

// imageBuildStarts opens the line Takt writes as it builds an image.
const imageBuildStarts = "takt: building "

// jobTail is the last n lines of a job's own output in its log; of an
// image build still going on, the last buildLast.
func jobTail(logs string, n, buildLast int) string {
	lines := strings.Split(strings.TrimRight(logs, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], commandStarts) {
			return tailLines(strings.Join(lines[i:], "\n"), n)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], imageBuildStarts) {
			build := lines[i+1:]
			last := min(len(build), buildLast)
			out := append([]string{}, lines[:i+1]...)
			if hidden := len(build) - last; hidden > 0 {
				out = append(out, fmt.Sprintf("... (%d lines of image build output)", hidden))
			}
			out = append(out, build[len(build)-last:]...)
			return tailLines(strings.Join(out, "\n"), n)
		}
	}
	return tailLines(logs, n)
}
