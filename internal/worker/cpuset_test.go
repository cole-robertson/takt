//go:build !windows

package worker

import (
	"context"
	"slices"
	"testing"
)

func TestCPUsetLists(t *testing.T) {
	if got := parseCPUset("0-3,6, 8-9"); !slices.Equal(got, []int{0, 1, 2, 3, 6, 8, 9}) {
		t.Fatalf("parse: %v", got)
	}
	if got := parseCPUset(""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
	if got := formatCPUset([]int{0, 1, 2, 3, 6, 8, 9}); got != "0-3,6,8-9" {
		t.Fatalf("format: %q", got)
	}
}

// A job gets the CPUs the fewest running jobs hold, so two 4-core jobs on
// a 12-CPU machine never share one, and a third goes on the free ones.
func TestPickCPUsPrefersTheLeastUsed(t *testing.T) {
	if got := pickCPUs(4, 12, nil); !slices.Equal(got, []int{0, 1, 2, 3}) {
		t.Fatalf("first: %v", got)
	}
	if got := pickCPUs(4, 12, []string{"0-3"}); !slices.Equal(got, []int{4, 5, 6, 7}) {
		t.Fatalf("second: %v", got)
	}
	if got := pickCPUs(4, 12, []string{"0-3", "4-7", ""}); !slices.Equal(got, []int{8, 9, 10, 11}) {
		t.Fatalf("third: %v", got)
	}
	// Overbooked: it shares the CPUs held by the fewest.
	if got := pickCPUs(2, 4, []string{"0-1", "0-1", "2"}); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("overbooked: %v", got)
	}
}

// A job that reserved every CPU, or none, or on an engine that can't say
// how many it has, sees them all.
func TestJobCPUsetOnlyNarrowsAReservation(t *testing.T) {
	oldTotal, oldSets := engineCPUs, jobCPUsets
	defer func() { engineCPUs, jobCPUsets = oldTotal, oldSets }()
	jobCPUsets = func(context.Context) []string { return []string{"0-1"} }
	engineCPUs = func(context.Context) int { return 8 }
	ctx := context.Background()
	if got := jobCPUset(ctx, 2); got != "2-3" {
		t.Fatalf("2 of 8: %q", got)
	}
	if got := jobCPUset(ctx, 8); got != "" {
		t.Fatalf("all 8: %q", got)
	}
	if got := jobCPUset(ctx, 0); got != "" {
		t.Fatalf("none asked: %q", got)
	}
	engineCPUs = func(context.Context) int { return 0 }
	if got := jobCPUset(ctx, 2); got != "" {
		t.Fatalf("unknown engine: %q", got)
	}
}
