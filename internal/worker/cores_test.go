package worker

import (
	"slices"
	"testing"
)

// A job that reserved 2 cores tells its tools so, in the variables they
// read for how many workers to start; what the job set itself stands.
func TestCoreEnvTellsToolsTheReservedCores(t *testing.T) {
	env := withCoreEnv([]string{"PARALLEL_WORKERS=6", "FOO=bar"}, 2)
	for _, want := range []string{"PARALLEL_WORKERS=6", "OMP_NUM_THREADS=2", "CARGO_BUILD_JOBS=2", "GOMAXPROCS=2", "MAKEFLAGS=-j2", "CMAKE_BUILD_PARALLEL_LEVEL=2", "PYTEST_XDIST_AUTO_NUM_WORKERS=2"} {
		if !slices.Contains(env, want) {
			t.Errorf("no %s in %q", want, env)
		}
	}
	if slices.Contains(env, "PARALLEL_WORKERS=2") {
		t.Errorf("overrode the job's own PARALLEL_WORKERS: %q", env)
	}
	if got := withCoreEnv(nil, 0); len(got) != 0 {
		t.Errorf("a job that reserved no cores got %q", got)
	}
}
