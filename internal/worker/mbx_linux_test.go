package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

func TestRustContainerJobBuildsThroughMbx(t *testing.T) {
	dir := dockerTest(t)
	s, ok := mbxOnWorker(context.Background())
	if !ok {
		t.Skip("no mbx on this machine")
	}
	_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte("[package]\nname = \"hello\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nitoa = \"1\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "src", "main.rs"), []byte(`fn main() { println!("n={}", itoa::Buffer::new().format(42)); }`), 0o644)
	res, out := runTestJob(t, dir, &model.Container{Image: "rust:1"}, `cargo run -q && readlink target`)
	if res.ExitCode != 0 || !strings.Contains(out, "n=42") || !strings.Contains(out, "Cargo runs through mbx") {
		t.Fatalf("exit %d:\n%s", res.ExitCode, out)
	}
	if !strings.Contains(out, s.CacheDir) {
		t.Fatalf("target/ isn't in mbx's cache %s:\n%s", s.CacheDir, out)
	}
}
