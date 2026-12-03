package worker

import (
	"strconv"
	"strings"
)

// A test runner or build tool starts one worker per core it sees: a Rails
// suite reserved 1 core, saw the machine's 24, and started 24 test
// workers and as many browsers, which filled its memory cap. A job's
// container sees only the cores it reserved (cpuset.go), and every job
// gets the well-known variables that tell tools how many workers to
// start, from the cores it reserved, unless the job set them itself.

// CoreEnvVars are the variables a job gets from its reserved cores, in the
// order they are set: Rails' parallel tests, OpenMP, Cargo, Go, make,
// CMake and pytest-xdist's -n auto.
var CoreEnvVars = []string{
	"PARALLEL_WORKERS",
	"OMP_NUM_THREADS",
	"CARGO_BUILD_JOBS",
	"GOMAXPROCS",
	"MAKEFLAGS",
	"CMAKE_BUILD_PARALLEL_LEVEL",
	"PYTEST_XDIST_AUTO_NUM_WORKERS",
}

// coreEnvValue is what variable k says for a job that reserved cores.
func coreEnvValue(k string, cores int) string {
	if k == "MAKEFLAGS" {
		return "-j" + strconv.Itoa(cores)
	}
	return strconv.Itoa(cores)
}

// coreEnv is CoreEnvVars for a job that reserved cores, leaving out every
// variable set says the job set itself. None when it reserved none.
func coreEnv(cores int, set func(k string) bool) []string {
	if cores <= 0 {
		return nil
	}
	var out []string
	for _, k := range CoreEnvVars {
		if !set(k) {
			out = append(out, k+"="+coreEnvValue(k, cores))
		}
	}
	return out
}

// withCoreEnv adds coreEnv to a job's KEY=VALUE environment.
func withCoreEnv(env []string, cores int) []string {
	return append(env, coreEnv(cores, func(k string) bool { return envHas(env, k) })...)
}

// envHas says whether a KEY=VALUE list sets k.
func envHas(env []string, k string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return true
		}
	}
	return false
}
