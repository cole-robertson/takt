package worker

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/model"
)

func TestExecRefusesMissingWorkDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	var out bytes.Buffer
	res := Exec(context.Background(), ExecRequest{
		JobID:    "missing-cwd-test",
		Command:  "echo SHOULD_NOT_RUN",
		WorkDir:  missing,
		Cores:    1,
		MemMB:    128,
		Priority: model.PriorityCheck,
	}, &out)
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for missing WorkDir, got %+v", res)
	}
	if strings.Contains(out.String(), "SHOULD_NOT_RUN") {
		t.Fatalf("command ran despite missing WorkDir: %q", out.String())
	}
	if !strings.Contains(res.InfraError, "working directory does not exist") {
		t.Fatalf("expected clear error message, got %q", res.InfraError)
	}
}
