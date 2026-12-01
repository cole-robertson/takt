package coord

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The dashboard's tab shows Takt's mark, even on localhost: the page links
// icon files, and each is served as itself, never as the dashboard's HTML.
func TestDashboardServesTaktFavicon(t *testing.T) {
	for _, link := range []string{`href="/favicon.ico"`, `href="/favicon.svg"`, `href="/apple-touch-icon.png"`} {
		if !bytes.Contains(dashboardHTML, []byte(link)) {
			t.Fatalf("the dashboard doesn't link %s", link)
		}
	}
	h := (&Coordinator{}).WebHandler()
	for path, want := range map[string]string{"/favicon.svg": "image/svg+xml", "/favicon.ico": "image/x-icon", "/apple-touch-icon.png": "image/png"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != 200 || rec.Header().Get("Content-Type") != want || rec.Body.Len() == 0 {
			t.Fatalf("%s: %d %q (%d bytes)", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
		if bytes.Contains(rec.Body.Bytes(), []byte("<html")) {
			t.Fatalf("%s served the dashboard page", path)
		}
	}
	if !bytes.Contains(faviconSVG, []byte("ff4d1a")) {
		t.Fatal("the favicon isn't Takt's mark")
	}
}
