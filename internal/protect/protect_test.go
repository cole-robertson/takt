package protect

import "testing"

func TestDefaultMemorySizing(t *testing.T) {
	if got := DefaultMemoryLow(65536); got != "16G" {
		t.Fatalf("64G host: expected 16G, got %q", got)
	}
	if got := DefaultMemoryLow(61440); got != "15G" {
		t.Fatalf("60G host: expected 15G, got %q", got)
	}
	if got := DefaultMemoryLow(32768); got != "8G" {
		t.Fatalf("32G host: expected 8G, got %q", got)
	}
	if got := DefaultMemoryLow(16384); got != "4G" {
		t.Fatalf("16G host: expected 4G, got %q", got)
	}
	if got := DefaultMemoryMax(61440); got != "54G" {
		t.Fatalf("60G host max: expected 54G, got %q", got)
	}
}

func TestIsKnownAgent(t *testing.T) {
	for _, name := range []string{"claude", "codex", "agy", "herdr", "cursor-agent", "gemini"} {
		if !isKnownAgent(name) {
			t.Fatalf("expected %q to be recognized as an agent", name)
		}
	}
	if isKnownAgent("bash") {
		t.Fatalf("bash should not be recognized as an agent")
	}
}
