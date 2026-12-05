package coord

import (
	"net/http/httptest"
	"strings"
	"testing"
	"text/template"

	"takt.now/takt"
)

// A stable coordinator's join line installs Takt on Linux from the
// package repositories, through the coordinator's own copy of install.sh;
// a pre-release or development coordinator serves its own build, which no
// repository has.
func TestJoinLineInstallsThePackageOnLinux(t *testing.T) {
	tmpl := template.Must(template.New("install").Delims("[[", "]]").Parse(installScript))
	render := func(version string) string {
		var b strings.Builder
		if err := tmpl.Execute(&b, installData("192.0.2.1:7743", []string{"https://192.0.2.1:7743"}, "sha256//x", version)); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	stable := render("0.2.0")
	if !strings.Contains(stable, `if [ "$os" = linux ] && [ -n "1" ]; then`) || !strings.Contains(stable, `"$URL/install.sh"`) || !strings.Contains(stable, "TAKT_NO_NEXT=1 sh") {
		t.Errorf("stable:\n%s", stable)
	}
	for _, v := range []string{"0.2.0-rc.1", "0.2.0-dev", "dev"} {
		if s := render(v); !strings.Contains(s, `if [ "$os" = linux ] && [ -n "" ]; then`) {
			t.Errorf("%s takes the package path", v)
		}
	}
	t.Setenv("TAKT_RELEASE_URL", "http://lab.test/release")
	if s := render("0.2.0"); !strings.Contains(s, `if [ "$os" = linux ] && [ -n "" ]; then`) {
		t.Error("a lab's coordinator takes the package path")
	}

	rec := httptest.NewRecorder()
	(&Coordinator{}).serveInstallSh(rec, httptest.NewRequest("GET", "https://192.0.2.1:7743/install.sh", nil))
	if rec.Body.String() != takt.InstallScript || !strings.Contains(rec.Body.String(), "KEY_FINGERPRINT=B0B95BF2B3E883399AD408210F7B5D50F63E25E8") {
		t.Error("/install.sh isn't install.sh")
	}
}
