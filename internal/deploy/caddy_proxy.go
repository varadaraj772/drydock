package deploy

import (
	"context"

	"github.com/varadaraj772/drydock/internal/caddy"
)

// CaddyProxy adapts caddy.Client to the deploy Proxy interface.
type CaddyProxy struct {
	Client *caddy.Client
}

// EnsureRoute creates or updates a project's route.
func (p *CaddyProxy) EnsureRoute(ctx context.Context, projectID, host, upstream string) error {
	return p.Client.EnsureRoute(ctx, caddy.Route{
		ProjectID: projectID,
		Host:      host,
		Upstream:  upstream,
	})
}

// SwapUpstream atomically moves traffic to a new candidate.
func (p *CaddyProxy) SwapUpstream(ctx context.Context, projectID, upstream string) error {
	return p.Client.SwapUpstream(ctx, projectID, upstream)
}

// DeleteRoute removes a project route.
func (p *CaddyProxy) DeleteRoute(ctx context.Context, projectID string) error {
	return p.Client.DeleteRoute(ctx, projectID)
}
