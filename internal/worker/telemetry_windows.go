//go:build windows

package worker

import "takt.now/takt/internal/model"

func probePkgManager() string {
	return "winget"
}

func probeTelemetry(memTotalMB, memAvailMB int, gpus []model.GPU) *model.MachineTelemetry {
	return &model.MachineTelemetry{}
}
