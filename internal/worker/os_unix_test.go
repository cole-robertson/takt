//go:build !windows

package worker

import "testing"

func TestParseDarwinMemoryPressurePct(t *testing.T) {
	sample := "The system has 17179869184 (1048576 pages with a page size of 16384).\nSystem-wide memory free percentage: 70%\n"
	if got := parseDarwinMemoryPressurePct(sample); got != 70 {
		t.Fatalf("expected 70, got %d", got)
	}
}
