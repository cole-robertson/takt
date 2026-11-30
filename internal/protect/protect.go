package protect

import (
	"fmt"
	"strings"
)

// Result describes the outcome of `takt protect` or `takt protect --self`.
type Result struct {
	OS               string   `json:"os"`
	Protected        bool     `json:"protected"`
	AlreadyProtected bool     `json:"already_protected,omitempty"`
	Slice            string   `json:"slice,omitempty"`
	Scope            string   `json:"scope,omitempty"`
	AgentPID         int      `json:"agent_pid,omitempty"`
	AgentName        string   `json:"agent_name,omitempty"`
	MemoryLow        string   `json:"memory_low,omitempty"`
	MemoryMax        string   `json:"memory_max,omitempty"`
	SlicesWritten    []string `json:"slices_written,omitempty"`
	// Notes say what of the protection this machine can't apply, and the
	// command that fixes it.
	Notes   []string `json:"notes,omitempty"`
	Message string   `json:"message"`
}

// KnownAgentNames lists process basenames recognized as coding agent sessions
// when walking up the process tree for `takt protect --self` or macOS/Windows headroom.
var KnownAgentNames = []string{
	"claude",
	"codex",
	"agy",
	"antigravity",
	"cursor-agent",
	"gemini",
	"copilot",
	"opencode",
	"grok",
}

func isKnownAgent(comm string) bool {
	low := strings.ToLower(strings.TrimSpace(comm))
	for _, k := range KnownAgentNames {
		if low == k || strings.HasPrefix(low, k+"-") {
			return true
		}
	}
	return false
}

func sanitizeUnitPart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "session"
	}
	if len(out) > 28 {
		out = out[:28]
	}
	return out
}

// DefaultMemoryLow computes min(16G, 25% of totalMB) with a 1G floor.
func DefaultMemoryLow(totalMB int) string {
	if totalMB <= 0 {
		return "16G"
	}
	gb := (totalMB / 4) / 1024
	if gb < 1 {
		gb = 1
	}
	if gb > 16 {
		gb = 16
	}
	return fmt.Sprintf("%dG", gb)
}

// DefaultMemoryMax computes ~90% of totalMB so the desktop stays alive.
func DefaultMemoryMax(totalMB int) string {
	if totalMB <= 0 {
		return "54G"
	}
	gb := int(float64(totalMB)*0.90) / 1024
	if gb < 2 {
		gb = 2
	}
	return fmt.Sprintf("%dG", gb)
}
