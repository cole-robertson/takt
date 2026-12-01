package worker

import (
	"context"
	"os"

	"takt.now/takt/internal/registry"
)

// registryFor says how this job reaches the coordinator's registry: what
// the job brought (the coordinator's own machine, the Mac's Linux VM), else
// the link this worker joined with. nil means build here only.
func registryFor(req ExecRequest) *registry.Access {
	if os.Getenv("TAKT_REGISTRY") == "off" {
		return nil
	}
	if req.Registry != nil {
		return req.Registry
	}
	cfg, err := loadLinkConfig()
	if err != nil || cfg.Token == "" || cfg.Pin == "" {
		return nil
	}
	return &registry.Access{URLs: cfg.Addresses(), Pin: cfg.Pin, Token: cfg.Token}
}

// openRegistry opens the loopback proxy and returns its host:port; tests
// replace it.
var openRegistry = func(ctx context.Context, acc registry.Access) (string, func(), error) {
	p, err := registry.OpenProxy(ctx, acc)
	if err != nil {
		return "", nil, err
	}
	return p.Addr, p.Close, nil
}
