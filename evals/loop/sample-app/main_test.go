package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strconv"
	"testing"
)

func TestGreeting(t *testing.T) {
	if got := Greeting(""); got != "Hello, Takt!" {
		t.Fatalf("expected Hello, Takt!, got %q", got)
	}
	if got := Greeting("Fleet"); got != "Hello, Fleet!" {
		t.Fatalf("expected Hello, Fleet!, got %q", got)
	}
}

func TestHeavyWorkSimulation(t *testing.T) {
	// Realistic CPU/memory work when SUITE_ITERATIONS is set (default quick for CI).
	iters := 5000
	if raw := os.Getenv("SUITE_ITERATIONS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			iters = n
		}
	}
	buf := []byte("takt-sample-workload")
	t.Logf("SUITE_ITERATIONS=%d", iters)
	// 10 rounds per iteration so SUITE_ITERATIONS=500000 takes ~2-3s (verifiably exercises --env).
	for i := 0; i < iters*10; i++ {
		sum := sha256.Sum256(buf)
		buf = sum[:]
	}
	if fmt.Sprintf("%x", buf[:2]) == "" {
		t.Fatal("unreachable")
	}
}
