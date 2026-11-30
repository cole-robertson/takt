//go:build windows

package worker

import "takt.now/takt/internal/model"

// probeTelemetry is CPU use only on Windows, which has no load average.
func probeTelemetry(memTotalMB, memAvailMB int, gpus []model.GPU) *model.MachineTelemetry {
	return &model.MachineTelemetry{CPUUserPct: probeCPU()}
}
