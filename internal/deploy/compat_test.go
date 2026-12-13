package deploy_test

import (
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
)

// Compile-time wiring checks.
var (
	_ deploy.Runtime = (*docker.Client)(nil)
	_ deploy.Proxy   = (*deploy.CaddyProxy)(nil)
)
