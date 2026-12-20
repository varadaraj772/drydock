package node

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

// LocalNode wraps Drydock's existing local Unix socket Docker and Caddy
// clients without changing single-node behavior.
type LocalNode struct {
	id, name string
	docker   *docker.Client
	caddy    *caddy.Client

	mu     sync.Mutex
	closed bool
}

// NewLocalNode builds a local NodeClient. A nil client is tolerated for
// diagnostics/tests that only need the other surface.
func NewLocalNode(id, name string, dockerClient *docker.Client, caddyClient *caddy.Client) *LocalNode {
	if id == "" {
		id = "local"
	}
	if name == "" {
		name = "local"
	}
	return &LocalNode{id: id, name: name, docker: dockerClient, caddy: caddyClient}
}

// DockerHTTPClient returns the local Docker Engine API HTTP client.
func (l *LocalNode) DockerHTTPClient() *http.Client {
	if l == nil || l.docker == nil {
		return nil
	}
	return l.docker.HTTPClient()
}

// CaddyHTTPClient returns the local Caddy Admin API HTTP client.
func (l *LocalNode) CaddyHTTPClient() *http.Client {
	if l == nil || l.caddy == nil {
		return nil
	}
	return l.caddy.HTTPClient()
}

// DockerClient returns the wrapped local Docker client.
func (l *LocalNode) DockerClient() *docker.Client {
	if l == nil {
		return nil
	}
	return l.docker
}

// CaddyClient returns the wrapped local Caddy client.
func (l *LocalNode) CaddyClient() *caddy.Client {
	if l == nil {
		return nil
	}
	return l.caddy
}

// Health verifies the local Docker and Caddy sockets are reachable.
func (l *LocalNode) Health(ctx context.Context) (NodeStatus, error) {
	if l == nil {
		return statusFor("local", "local", db.ServerModeLocal, db.ServerStatusOffline,
			errors.New("local node is not configured"))
	}
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return statusFor(l.id, l.name, db.ServerModeLocal, db.ServerStatusOffline,
			errors.New("local node is closed"))
	}
	if l.docker == nil {
		return statusFor(l.id, l.name, db.ServerModeLocal, db.ServerStatusOffline,
			errors.New("local Docker client is not configured"))
	}
	if err := l.docker.Ping(ctx); err != nil {
		return statusFor(l.id, l.name, db.ServerModeLocal, db.ServerStatusOffline, err)
	}
	if l.caddy != nil {
		if err := l.caddy.Ping(ctx); err != nil {
			return statusFor(l.id, l.name, db.ServerModeLocal, "degraded", fmt.Errorf("caddy: %w", err))
		}
	}
	return statusFor(l.id, l.name, db.ServerModeLocal, db.ServerStatusOnline, nil)
}

// Close releases idle local connections. The owning daemon still closes its
// long-lived local clients separately during full shutdown.
func (l *LocalNode) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if ctx := l.DockerHTTPClient(); ctx != nil {
		ctx.CloseIdleConnections()
	}
	if l.caddy != nil {
		l.caddy.CloseIdleConnections()
	}
	return nil
}
