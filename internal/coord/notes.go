package coord

import (
	"context"
	"fmt"
	"os"
	"sync"
)

// Notes collects what ShipProject tells the submitter (takt.yml keys it
// ignores, a job that runs --here instead, secrets it couldn't resolve).
// The CLI's submitter reads them on stderr; an MCP server's stderr goes
// nowhere anyone looks, so it gathers them here for the tool result.
type Notes struct {
	mu    sync.Mutex
	lines []string
}

type notesKey struct{}

// WithNotes returns a context whose ShipProject notes are also kept in the
// returned Notes.
func WithNotes(ctx context.Context) (context.Context, *Notes) {
	n := &Notes{}
	return context.WithValue(ctx, notesKey{}, n), n
}

// Lines returns the notes so far, in order.
func (n *Notes) Lines() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.lines...)
}

// note tells the submitter something on stderr, as Takt always has, and
// keeps it in the context's Notes when there are any.
func note(ctx context.Context, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	fmt.Fprintf(os.Stderr, "takt: %s\n", msg)
	if n, ok := ctx.Value(notesKey{}).(*Notes); ok {
		n.mu.Lock()
		n.lines = append(n.lines, msg)
		n.mu.Unlock()
	}
}
