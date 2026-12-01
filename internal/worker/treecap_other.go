//go:build !darwin && !windows

package worker

import "os/exec"

// systemProcs lists the machine's processes with ps.
func systemProcs() ([]procEntry, error) {
	raw, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,pgid=").Output()
	if err != nil {
		return nil, err
	}
	return parsePSProcs(string(raw)), nil
}

// systemProcsMemKB is each process's resident size.
func systemProcsMemKB(pids []int) map[int]int64 { return psMemKB(pids) }
