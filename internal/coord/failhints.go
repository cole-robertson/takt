package coord

import (
	"io"
	"os"
	"slices"
	"strings"

	"takt.now/takt/internal/model"
)

// failLogTailBytes is how much of the end of a failed job's log Takt reads
// for what it can tell the submitter about the failure.
const failLogTailBytes = 64 << 10

// logTail is the last n bytes of the log at path, "" when there is none.
func logTail(path string, n int64) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > n {
		if _, err := f.Seek(st.Size()-n, io.SeekStart); err != nil {
			return ""
		}
	}
	b, _ := io.ReadAll(io.LimitReader(f, n))
	return string(b)
}

// failHints are what a failed job's log says the submitter should change
// to run it again, as lines for takt run, takt wait and MCP wait.
func failHints(j model.Job, tail string) []string {
	var out []string
	if what := needsXcode(tail); what != "" && !slices.Contains(j.Needs.Features, "xcode") && !slices.Contains(j.Needs.Features, "ios-simulator") {
		out = append(out, what+" comes with Xcode, which a darwin job doesn't have (only the command line tools): run it again with --feature xcode")
	}
	return out
}

// needsXcode says what a log shows a build wanted of Xcode on a Mac with
// only the command line tools: XCTest (swift test, xcodebuild test) or
// xcodebuild itself; "" when nothing.
func needsXcode(log string) string {
	switch {
	case strings.Contains(log, "no such module 'XCTest'"),
		strings.Contains(log, "'XCTest/XCTest.h' file not found"),
		strings.Contains(log, "unable to find utility \"xctest\""):
		return "XCTest"
	case strings.Contains(log, "xcodebuild: command not found"),
		strings.Contains(log, "tool 'xcodebuild' requires Xcode"),
		strings.Contains(log, "unable to find utility \"xcodebuild\""),
		strings.Contains(log, "xcodebuild: not found"):
		return "xcodebuild"
	}
	return ""
}
