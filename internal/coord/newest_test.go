package coord

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
	"takt.now/takt/internal/selfupdate"
)

func TestTheCoordinatorsOwnWorkerHearsOfANewerRelease(t *testing.T) {
	c, err := New(Config{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	was := model.BuildVersion
	defer func() { model.BuildVersion = was }()

	token := func(x joinToken, name string) string {
		tok, err := c.tokens.mintToken(x)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.tokens.auth(tok, link.Hello{Machine: name}); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	own, other := token(joinToken{Coordinator: true}, "tower"), token(joinToken{}, "laptop")
	ask := func(tok string) string {
		r := httptest.NewRequest(http.MethodGet, "/version", nil)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		c.serveVersion(w, r)
		if got := strings.TrimSpace(w.Body.String()); got != model.BuildVersion {
			t.Fatalf("the coordinator's version: %q", got)
		}
		return w.Header().Get(selfupdate.NewestHeader)
	}
	for _, tc := range []struct {
		name, coordinator, laptop string
		offline                   bool
		want                      string
	}{
		{"a worker was updated first", "0.4.1", "0.4.2", false, "0.4.2"},
		{"by number, not by letter", "0.9.0", "0.10.0", false, "0.10.0"},
		{"the same release", "0.4.2", "0.4.2", false, ""},
		{"a worker behind", "0.4.2", "0.4.1", false, ""},
		{"a machine that is away", "0.4.1", "0.4.2", true, ""},
		{"a beta never moves a coordinator on a release", "0.4.1", "0.5.0-beta.1", false, ""},
		{"a beta moves one on a beta", "0.5.0-beta.1", "0.5.0-beta.2", false, "0.5.0-beta.2"},
		{"the release after a beta", "0.5.0-beta.1", "0.5.0", false, "0.5.0"},
		{"a development build", "0.4.1", "0.4.2+abc1234", false, ""},
		{"a coordinator on a development build", "0.4.1+abc1234", "0.4.2", false, ""},
		{"nonsense", "0.4.1", "9.9.9; rm -rf /", false, ""},
	} {
		model.BuildVersion = tc.coordinator
		_ = c.store.UpsertMachine(model.Machine{Name: "tower", Coordinator: true, Online: true, OS: "linux", Version: tc.coordinator})
		_ = c.store.UpsertMachine(model.Machine{Name: "laptop", Online: !tc.offline, OS: "linux", Version: tc.laptop})
		if got := ask(own); got != tc.want {
			t.Errorf("%s: its own worker heard %q, want %q", tc.name, got, tc.want)
		}
		if a, b := ask(other), ask(""); a != "" || b != "" {
			t.Errorf("%s: another worker heard %q, a stranger %q", tc.name, a, b)
		}
	}
}
