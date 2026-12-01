package coord

import (
	"bytes"
	"testing"
)

// The dashboard's tab shows Takt's mark, even on localhost.
func TestDashboardHasTaktFavicon(t *testing.T) {
	if !bytes.Contains(dashboardHTML, []byte(`<link rel="icon" type="image/svg+xml" href="data:image/svg+xml,`)) {
		t.Fatal("the dashboard has no favicon")
	}
	if !bytes.Contains(dashboardHTML, []byte("ff4d1a")) {
		t.Fatal("the favicon isn't Takt's mark")
	}
}
