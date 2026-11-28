package secrets

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSealAndOpenAndWrongKeyFails(t *testing.T) {
	dir := t.TempDir()
	k1 := filepath.Join(dir, "w1.key")
	k2 := filepath.Join(dir, "w2.key")

	pub1, err := EnsureWorkerKey(k1)
	if err != nil {
		t.Fatalf("EnsureWorkerKey w1: %v", err)
	}
	if _, err := EnsureWorkerKey(k2); err != nil {
		t.Fatalf("EnsureWorkerKey w2: %v", err)
	}

	env := map[string]string{
		"RAILS_MASTER_KEY": "deadbeef0123456789",
		"API_KEY":          "sk-test-secret",
	}
	ct, err := Seal(pub1, env)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if strings.Contains(ct, "deadbeef") || strings.Contains(ct, "sk-test-secret") {
		t.Fatalf("ciphertext leaked plaintext: %s", ct)
	}

	got, err := Open(k1, ct)
	if err != nil {
		t.Fatalf("Open w1: %v", err)
	}
	if got["RAILS_MASTER_KEY"] != env["RAILS_MASTER_KEY"] || got["API_KEY"] != env["API_KEY"] {
		t.Fatalf("unexpected decrypted env: %+v", got)
	}

	if _, err := Open(k2, ct); err == nil {
		t.Fatalf("expected wrong worker key w2 to fail decryption")
	}

	redacted := Redact("key=deadbeef0123456789 ok", []string{env["RAILS_MASTER_KEY"]})
	if strings.Contains(redacted, "deadbeef") || !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("unexpected redaction result: %q", redacted)
	}
}
