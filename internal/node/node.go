// Package node abstracts local Docker/Caddy sockets and remote SSH or
// outbound agent tunnels behind one NodeClient interface.
package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Node transport errors.
var (
	ErrNotFound    = errors.New("node: server not found")
	ErrUnavailable = errors.New("node: unavailable")
)

// Agent stream target protocol bytes. Only these allowlisted targets are
// accepted by the worker; arbitrary paths or TCP destinations are rejected.
const (
	targetDocker byte = 1
	targetCaddy  byte = 2
)

// NodeStatus is one node health and liveness snapshot.
type NodeStatus struct {
	ServerID   string    `json:"server_id"`
	Name       string    `json:"name,omitempty"`
	Mode       string    `json:"mode"`
	Status     string    `json:"status"`
	LastSeenAt time.Time `json:"last_seen_at,omitempty"`
	Message    string    `json:"message,omitempty"`
}

// NodeClient is the unified transport surface for local, SSH and agent nodes.
type NodeClient interface {
	DockerHTTPClient() *http.Client
	CaddyHTTPClient() *http.Client
	Health(ctx context.Context) (NodeStatus, error)
	Close() error
}

// newTunnelHTTPClient builds a pooled HTTP client whose transport always dials
// the supplied Unix socket path through the node tunnel. The network and
// address arguments are intentionally ignored; TCP admin ports are never used.
func newTunnelHTTPClient(dial func(ctx context.Context, path string) (net.Conn, error), socketPath string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, socketPath)
		},
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		MaxConnsPerHost:       8,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

func statusFor(id, name, mode, status string, err error) (NodeStatus, error) {
	now := time.Now().UTC()
	out := NodeStatus{
		ServerID: id, Name: name, Mode: mode, Status: status,
		LastSeenAt: now,
	}
	if err != nil {
		out.Status = "offline"
		out.Message = err.Error()
		return out, fmt.Errorf("node: %s (%s): %w", name, mode, err)
	}
	return out, nil
}
