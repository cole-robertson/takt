package container

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/model"
)

// DefaultSidecarMemMB is what a sidecar that declares no memory limit is
// counted at (and capped at) until Takt has measured it.
const DefaultSidecarMemMB = 1024

// ComposeService is the part of a compose service (`docker compose config
// --format json`) that says what runs beside the job and its memory limit.
type ComposeService struct {
	MemLimit  json.RawMessage           `json:"mem_limit"`
	DependsOn map[string]map[string]any `json:"depends_on"`
	Deploy    *struct {
		Resources struct {
			Limits struct {
				Memory json.RawMessage `json:"memory"`
			} `json:"limits"`
		} `json:"resources"`
	} `json:"deploy"`
}

// DeclaredMemMB is the service's own memory limit, or 0 when it sets none.
func (s ComposeService) DeclaredMemMB() int {
	if s.Deploy != nil {
		if mb := parseMemMB(s.Deploy.Resources.Limits.Memory); mb > 0 {
			return mb
		}
	}
	return parseMemMB(s.MemLimit)
}

// Sidecars names the services that start beside main: those the job names,
// else main's depends_on, else every other service.
func Sidecars(services map[string]ComposeService, main string, run []string) []string {
	out := append([]string(nil), run...)
	if len(out) == 0 {
		for name := range services[main].DependsOn {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		for name := range services {
			if name != main {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// SidecarMemory totals what c's sidecars may use: each one's declared limit,
// DefaultSidecarMemMB for one that sets none. allDeclared says every one set
// a limit, so the total is a hard ceiling.
func SidecarMemory(services map[string]ComposeService, c *model.Container) (totalMB int, allDeclared bool) {
	allDeclared = true
	for _, name := range Sidecars(services, c.Service, c.RunServices) {
		if mb := services[name].DeclaredMemMB(); mb > 0 {
			totalMB += mb
		} else {
			totalMB += DefaultSidecarMemMB
			allDeclared = false
		}
	}
	return totalMB, allDeclared
}

// MeasureSidecars fills c's sidecar memory from its compose files, read on
// this machine with `docker compose config`. Without docker it leaves them
// unset and the scheduler counts one default sidecar.
func MeasureSidecars(repoRoot string, c *model.Container) {
	if c == nil || len(c.Compose) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	args := []string{"compose"}
	for _, f := range c.Compose {
		args = append(args, "-f", filepath.Join(repoRoot, f))
	}
	args = append(args, "config", "--format", "json")
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return
	}
	var cfg struct {
		Services map[string]ComposeService `json:"services"`
	}
	if json.Unmarshal(out, &cfg) != nil {
		return
	}
	c.SidecarMemMB, c.SidecarsDeclared = SidecarMemory(cfg.Services, c)
}

// parseMemMB reads a compose memory value: bytes as a number or a string
// (what `compose config` prints), or a size like "512m" or "2g".
func parseMemMB(raw json.RawMessage) int {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var n float64
		if json.Unmarshal(raw, &n) != nil {
			return 0
		}
		return int(n / (1024 * 1024))
	}
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, "b")
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "k"):
		mult, s = 1024, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult, s = 1024*1024, strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "g"):
		mult, s = 1024*1024*1024, strings.TrimSuffix(s, "g")
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return int(n * mult / (1024 * 1024))
}
