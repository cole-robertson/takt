package hook

import "testing"

// ssh host bash -s <<'EOF' runs the heredoc on the other machine, as
// bash -c would.
func TestSSHShellReadsTheHeredoc(t *testing.T) {
	f := Check("ssh build-host bash -s <<'EOF'\ncd ~/w && nohup bash -c \"docker build -t x .\" &\nEOF", nil)
	if f == nil || f.Kind != kindContainer || f.Over != "build-host" || f.Run != "docker build -t x ." {
		t.Fatalf("ssh bash -s: %+v", f)
	}
	if f := Check("ssh -T me@box sh -s <<EOF\ncargo test\nEOF", nil); f == nil || f.Kind != kindTest || f.Over != "box" {
		t.Fatalf("ssh sh -s: %+v", f)
	}
	for _, cmd := range []string{
		"ssh box bash -s <<'EOF'\nuptime\nEOF",
		"ssh box cat > notes.txt <<'EOF'\ncargo test\nEOF",
		"ssh box bash script.sh <<'EOF'\ncargo test\nEOF",
	} {
		if f := Check(cmd, nil); f != nil {
			t.Errorf("%q: denied as %s", cmd, f.Kind)
		}
	}
}
