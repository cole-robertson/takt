package worker

import (
	"strings"
	"testing"
)

// A Mac that macOS keeps off the local network says so in its status, as
// a note: it still takes jobs over whatever link it has.
func TestLocalNetworkItem(t *testing.T) {
	if _, ok := localNetworkItem(false); ok {
		t.Error("a note while nothing blocks it")
	}
	item, ok := localNetworkItem(true)
	if !ok || !item.Info || item.Blocking || !strings.Contains(item.Detail, "allow takt in System Settings > Privacy & Security > Local Network") {
		t.Errorf("got %+v", item)
	}
}
