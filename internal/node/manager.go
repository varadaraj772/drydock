package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// ManagerOptions configures the thread-safe NodeClient registry.
type ManagerOptions struct {
	DB      *db.DB
	Secrets *secrets.Manager
	RootCtx context.Context
	Logger  *slog.Logger
}

// Options is an alias for ManagerOptions used by daemon and CLI wiring.
type Options = ManagerOptions

// Manager caches NodeClient instances by server_id, creates SSH clients on
// demand, and closes all clients cleanly on shutdown or root cancellation.
type Manager struct {
	db      *db.DB
	secrets *secrets.Manager
	log     *slog.Logger
	root    context.Context
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}

	mu      sync.Mutex
	clients map[string]NodeClient
	closed  bool
	once    sync.Once
}

// NewManager builds a node registry and starts root-context lifecycle watch.
func NewManager(opts ManagerOptions) *Manager {
	root := opts.RootCtx
	if root == nil {
		root = context.Background()
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(root)
	m := &Manager{
		db: opts.DB, secrets: opts.Secrets, log: opts.Logger,
		root: root, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		clients: make(map[string]NodeClient),
	}
	go func() {
		select {
		case <-root.Done():
			_ = m.Close()
		case <-m.done:
		}
	}()
	return m
}

// Register caches a NodeClient for a server_id, replacing and closing any
// older client for the same ID.
func (m *Manager) Register(serverID string, client NodeClient) {
	if m == nil || client == nil {
		return
	}
	serverID = normalizeServerID(serverID)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = client.Close()
		return
	}
	old := m.clients[serverID]
	m.clients[serverID] = client
	m.mu.Unlock()
	if old != nil && old != client {
		_ = old.Close()
	}
}

// Unregister removes a client only if it is still the registered instance.
func (m *Manager) Unregister(serverID string, client NodeClient) bool {
	if m == nil {
		return false
	}
	serverID = normalizeServerID(serverID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if current, ok := m.clients[serverID]; ok && current == client {
		delete(m.clients, serverID)
		return true
	}
	return false
}

// Lookup returns a cached client without dialing or creating anything.
func (m *Manager) Lookup(serverID string) (NodeClient, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	client, ok := m.clients[normalizeServerID(serverID)]
	return client, ok
}

// Get returns a cached NodeClient or creates one for a configured SSH server.
func (m *Manager) Get(ctx context.Context, serverID string) (NodeClient, error) {
	if m == nil {
		return nil, fmt.Errorf("%w: node manager is not configured", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	serverID = normalizeServerID(serverID)
	m.mu.Lock()
	if client, ok := m.clients[serverID]; ok && client != nil {
		m.mu.Unlock()
		return client, nil
	}
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, fmt.Errorf("%w: node manager is closed", ErrUnavailable)
	}
	if m.db == nil {
		return nil, fmt.Errorf("%w: server %s is not registered", ErrNotFound, serverID)
	}
	server, err := m.db.GetServer(ctx, serverID)
	if errors.Is(err, db.ErrNotFound) {
		server, err = m.db.GetServerByName(ctx, serverID)
	}
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, serverID)
		}
		return nil, err
	}
	switch server.Mode {
	case db.ServerModeLocal:
		// Local client must be registered by the daemon/CLI with existing clients.
		return nil, fmt.Errorf("%w: local node client is not registered", ErrUnavailable)
	case db.ServerModeAgent:
		return nil, fmt.Errorf("%w: agent node %s is offline", ErrUnavailable, server.Name)
	case db.ServerModeSSH:
		client, err := m.newSSHClient(server)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			_ = client.Close()
			return nil, fmt.Errorf("%w: node manager is closed", ErrUnavailable)
		}
		if existing, ok := m.clients[server.ID]; ok && existing != nil {
			m.mu.Unlock()
			_ = client.Close()
			return existing, nil
		}
		m.clients[server.ID] = client
		m.mu.Unlock()
		return client, nil
	default:
		return nil, fmt.Errorf("%w: unsupported server mode %q", ErrUnavailable, server.Mode)
	}
}

func (m *Manager) newSSHClient(server *db.Server) (NodeClient, error) {
	if m.secrets == nil {
		return nil, fmt.Errorf("%w: secrets manager is required to decrypt SSH keys", ErrUnavailable)
	}
	if len(server.SSHKeyEnc) == 0 {
		return nil, fmt.Errorf("%w: server %s has no SSH key", ErrUnavailable, server.Name)
	}
	key, err := m.secrets.OpenInstance(
		secrets.ServerSSHKeyName(server.ID), secrets.ServerSSHKeyKind, server.SSHKeyEnc,
	)
	if err != nil {
		return nil, fmt.Errorf("node: decrypt SSH key for %s: %w", server.Name, err)
	}
	client, err := NewSSHNode(SSHConfig{
		ServerID: server.ID, Name: server.Name, Host: server.Host,
		Port: server.SSHPort, User: server.SSHUser, PrivateKey: key,
		KnownHostsPath: server.SSHKnownHosts, HostKeyFingerprint: server.SSHHostFingerprint,
		RootCtx: m.ctx,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

// Remove closes and removes one cached client.
func (m *Manager) Remove(serverID string) error {
	if m == nil {
		return nil
	}
	serverID = normalizeServerID(serverID)
	m.mu.Lock()
	client := m.clients[serverID]
	delete(m.clients, serverID)
	m.mu.Unlock()
	if client != nil {
		return client.Close()
	}
	return nil
}

// Close gracefully closes every cached NodeClient. It is idempotent.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	var errs []error
	m.once.Do(func() {
		m.cancel()
		m.mu.Lock()
		m.closed = true
		clients := make([]NodeClient, 0, len(m.clients))
		for _, client := range m.clients {
			if client != nil {
				clients = append(clients, client)
			}
		}
		m.clients = make(map[string]NodeClient)
		m.mu.Unlock()
		close(m.done)
		for _, client := range clients {
			if err := client.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	})
	return errors.Join(errs...)
}

func normalizeServerID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return db.ServerModeLocal
	}
	return value
}
