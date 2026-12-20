package node

import (
	"context"
	"fmt"
	"strings"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/metrics"
)

var (
	_ deploy.NodeResolver     = (*Resolver)(nil)
	_ metrics.RuntimeResolver = (*Resolver)(nil)
)

// Resolver maps project server_id values to per-node Docker and Caddy clients.
// It reuses the existing local clients for "local" so single-node behavior is
// unchanged, and creates pooled SDK wrappers over remote NodeClient HTTP
// transports for SSH and agent nodes.
type Resolver struct {
	Manager *Manager
	Local   *LocalNode
}

// NewResolver builds a node resolver.
func NewResolver(manager *Manager, local *LocalNode) *Resolver {
	return &Resolver{Manager: manager, Local: local}
}

// Clients returns Docker and Caddy clients for a server_id or server name.
func (r *Resolver) Clients(ctx context.Context, serverID string) (*docker.Client, *caddy.Client, error) {
	id := normalizeServerID(serverID)
	if id == db.ServerModeLocal && r != nil && r.Local != nil {
		dockerClient := r.Local.DockerClient()
		caddyClient := r.Local.CaddyClient()
		if dockerClient != nil && caddyClient != nil {
			return dockerClient, caddyClient, nil
		}
	}
	if r == nil || r.Manager == nil {
		return nil, nil, fmt.Errorf("%w: node resolver is not configured", ErrUnavailable)
	}
	client, err := r.Manager.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if local, ok := client.(*LocalNode); ok && local.DockerClient() != nil && local.CaddyClient() != nil {
		return local.DockerClient(), local.CaddyClient(), nil
	}
	dockerHTTP := client.DockerHTTPClient()
	if dockerHTTP == nil {
		return nil, nil, fmt.Errorf("%w: node %s has no Docker client", ErrUnavailable, id)
	}
	dockerClient, err := docker.NewFromHTTPClient(dockerHTTP)
	if err != nil {
		return nil, nil, err
	}
	caddyHTTP := client.CaddyHTTPClient()
	if caddyHTTP == nil {
		return nil, nil, fmt.Errorf("%w: node %s has no Caddy client", ErrUnavailable, id)
	}
	caddyClient := caddy.NewWithHTTPClient(caddyHTTP)
	return dockerClient, caddyClient, nil
}

// ResolveNode implements deploy.NodeResolver.
func (r *Resolver) ResolveNode(ctx context.Context, serverID string) (deploy.Runtime, deploy.Proxy, error) {
	dockerClient, caddyClient, err := r.Clients(ctx, serverID)
	if err != nil {
		return nil, nil, err
	}
	return dockerClient, &deploy.CaddyProxy{Client: caddyClient}, nil
}

// ResolveStatsSource implements metrics.RuntimeResolver.
func (r *Resolver) ResolveStatsSource(ctx context.Context, serverID string) (metrics.StatsSource, error) {
	dockerClient, _, err := r.Clients(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return dockerClient, nil
}

// DockerClient returns the Docker client for a specific node.
func (r *Resolver) DockerClient(ctx context.Context, serverID string) (*docker.Client, error) {
	dockerClient, _, err := r.Clients(ctx, serverID)
	return dockerClient, err
}

// ServerIDForInput resolves a server name or ID against the database.
func (r *Resolver) ServerIDForInput(ctx context.Context, nameOrID string) (string, error) {
	value := strings.TrimSpace(nameOrID)
	if value == "" || value == db.ServerModeLocal {
		return db.ServerModeLocal, nil
	}
	if r == nil || r.Manager == nil || r.Manager.db == nil {
		return value, nil
	}
	server, err := r.Manager.db.GetServer(ctx, value)
	if err != nil {
		server, err = r.Manager.db.GetServerByName(ctx, value)
	}
	if err != nil {
		return "", err
	}
	return server.ID, nil
}
