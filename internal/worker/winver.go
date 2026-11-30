package worker

import "strings"

// windowsVersion is the line ver prints ("Microsoft Windows [Version
// 10.0.26200.6584]") from a command's output.
func windowsVersion(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Microsoft Windows") {
			return l
		}
	}
	return ""
}
