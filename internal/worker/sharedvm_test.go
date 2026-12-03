//go:build !windows

package worker

import "testing"

// A shared VM gets the machine but what the host keeps: at least 4 GB or a
// quarter of its memory, and 2 cores.
func TestSharedVMGetsTheMachineButWhatTheHostKeeps(t *testing.T) {
	for _, c := range []struct{ totalMB, cpus, wantCPUs, wantMB int }{
		{16384, 10, 8, 12288},
		{8192, 8, 6, 4096},
		{65536, 24, 22, 49152},
		{4096, 2, 1, 2048},
	} {
		cpus, mem := SharedVMSize(c.totalMB, c.cpus)
		if cpus != c.wantCPUs || mem != c.wantMB {
			t.Errorf("%d MB, %d cores: got %d cores, %d MB; want %d, %d", c.totalMB, c.cpus, cpus, mem, c.wantCPUs, c.wantMB)
		}
	}
}
