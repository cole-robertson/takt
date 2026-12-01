package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"takt.now/takt/internal/coord"
)

// MCP run answers a refusal, or a coordinator nobody answers for, as a
// tool error with the reason, and never runs the command in place.
func TestRunNeverFallsBackInPlace(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	cmd := "touch " + marker

	cs, _ := agentSession(t)
	text, isErr := callText(t, cs, "run", map[string]any{"command": cmd, "features": []string{"sparc"}})
	if !isErr || !strings.Contains(text, "no machine can run a job that needs sparc") {
		t.Errorf("refused: %q %v", text, isErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := newServer(coord.NewClient(t.TempDir()), nil).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	down, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	text, isErr = callText(t, down, "run", map[string]any{"command": cmd, "here": true})
	if !isErr || !strings.Contains(text, "connect to takt coordinator") {
		t.Errorf("no coordinator: %q %v", text, isErr)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command ran in place")
	}
}
