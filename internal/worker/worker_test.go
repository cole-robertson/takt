package worker

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"takt.now/takt/internal/gitship"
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

func TestRunExecExportsTaktCoresAndMemMB(t *testing.T) {
	var out bytes.Buffer
	res := RunExec(context.Background(), ExecRequest{
		JobID:    "sizing-env-test",
		Command:  `echo "CORES=$TAKT_CORES MEM=$TAKT_MEM_MB JOB=$TAKT_JOB_ID"`,
		WorkDir:  t.TempDir(),
		Cores:    6,
		MemMB:    8192,
		Priority: model.PriorityCheck,
	}, &out)
	if res.ExitCode != 0 {
		t.Fatalf("RunExec failed: %+v out=%q", res, out.String())
	}
	if !strings.Contains(out.String(), "CORES=6 MEM=8192 JOB=sizing-env-test") {
		t.Fatalf("expected TAKT_CORES/TAKT_MEM_MB/TAKT_JOB_ID in output, got %q", out.String())
	}
}

func TestFormatMemCap(t *testing.T) {
	cases := map[int]string{512: "512M", 8192: "8G", 1536: "1.5G", 14336: "14G"}
	for mb, want := range cases {
		if got := formatMemCap(mb); got != want {
			t.Errorf("formatMemCap(%d) = %q, want %q", mb, got, want)
		}
	}
}

func TestParseDarwinMemoryPressurePct(t *testing.T) {
	sample := "The system has 17179869184 (1048576 pages with a page size of 16384).\nSystem-wide memory free percentage: 70%\n"
	if got := parseDarwinMemoryPressurePct(sample); got != 70 {
		t.Fatalf("expected 70, got %d", got)
	}
}

func TestWorkerTrustsMiseConfigAndWorkSubdir(t *testing.T) {
	src := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = src
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-q")
	_ = os.MkdirAll(filepath.Join(src, "crates", "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "mise.toml"), []byte("[env]\nTAKT_MISE_TEST = \"ok\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "crates", "sub", "marker.txt"), []byte("here\n"), 0o644)
	run("add", ".")
	run("commit", "--no-gpg-sign", "-q", "-m", "init")

	snapSHA, err := gitship.SnapshotCommit(src)
	if err != nil {
		t.Fatal(err)
	}
	bareRepo := filepath.Join(t.TempDir(), "repo.git")
	snapRef := "refs/takt/snap-mise-test"
	if err := gitship.PushSnapshot(src, bareRepo, snapRef, snapSHA); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	res := RunExec(context.Background(), ExecRequest{
		JobID:        "mise-subdir-test",
		Command:      `printf "TRUST=%s PWD=%s MARKER=%s\n" "$MISE_TRUSTED_CONFIG_PATHS" "$(pwd)" "$(cat marker.txt)"`,
		WorkDir:      "/nonexistent/submitter/path/crates/sub",
		WorkSubdir:   "crates/sub",
		RepoID:       "mise-test-repo",
		RemoteGitURL: bareRepo,
		SnapshotRef:  snapRef,
		Cores:        1,
		MemMB:        512,
		Priority:     model.PriorityCheck,
	}, &out)
	if res.ExitCode != 0 {
		t.Fatalf("RunExec failed: %+v out=%q", res, out.String())
	}
	got := out.String()
	wantTrust := filepath.Join(gitship.WorkerCacheDir(), "worktrees")
	if !strings.Contains(got, "TRUST="+wantTrust) {
		t.Fatalf("expected MISE_TRUSTED_CONFIG_PATHS to start with %q, got %q", wantTrust, got)
	}
	if !strings.Contains(got, "crates/sub MARKER=here") {
		t.Fatalf("expected WorkSubdir checkout with marker.txt, got %q", got)
	}
}
