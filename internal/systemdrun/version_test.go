package systemdrun

import "testing"

func TestParseVersion(t *testing.T) {
	for out, want := range map[string]int{
		"systemd 262 (262.2-1-arch)\n+PAM +AUDIT\n": 262,
		"systemd 255 (255.4-1ubuntu8.4)\n":          255,
		"bash: systemd-run: not found":              0,
		"":                                          0,
	} {
		if got := ParseVersion(out); got != want {
			t.Errorf("ParseVersion(%q) = %d, want %d", out, got, want)
		}
	}
}

// ManagedOOMMemoryPressureDurationSec= came in systemd 257: Ubuntu 24.04
// (255) and 256 refuse a set-property call that carries it.
func TestTakesOOMDuration(t *testing.T) {
	for version, want := range map[int]bool{0: true, 252: false, 255: false, 256: false, 257: true, 262: true} {
		if got := TakesOOMDuration(version); got != want {
			t.Errorf("TakesOOMDuration(%d) = %v, want %v", version, got, want)
		}
	}
}
