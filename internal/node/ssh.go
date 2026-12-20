package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/db"
)

const (
	defaultSSHPort        = 22
	defaultSSHDialTimeout = 10 * time.Second
	defaultKeepAlive      = 30 * time.Second
	remoteDockerSocket    = "/var/run/docker.sock"
)

// SSHConfig configures one pooled SSH-tunneled node. PrivateKey is plaintext
// only in memory after the encrypted database record is opened.
type SSHConfig struct {
	ServerID           string
	Name               string
	Host               string
	Port               int
	User               string
	PrivateKey         []byte
	KnownHostsPath     string
	HostKeyFingerprint string
	DockerSocketPath   string
	CaddySocketPath    string
	RootCtx            context.Context
	DialTimeout        time.Duration
	KeepAliveInterval  time.Duration
}

type sshEntry struct {
	client   *ssh.Client
	stop     chan struct{}
	stopOnce sync.Once
}

// SSHNode is one pooled SSH transport per remote server. Docker and Caddy
// HTTP clients tunnel over direct-streamlocal Unix socket channels; no TCP
// Docker admin port is ever opened.
type SSHNode struct {
	cfg     SSHConfig
	signer  ssh.Signer
	hostKey ssh.HostKeyCallback
	client  *ssh.ClientConfig

	ctx    context.Context
	cancel context.CancelFunc

	dockerHTTP *http.Client
	caddyHTTP  *http.Client

	mu     sync.Mutex
	entry  *sshEntry
	closed bool
	once   sync.Once
}

// NewSSHNode validates SSH settings and prepares the pooled transport.
func NewSSHNode(cfg SSHConfig) (*SSHNode, error) {
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.User = strings.TrimSpace(cfg.User)
	cfg.ServerID = strings.TrimSpace(cfg.ServerID)
	if cfg.ServerID == "" {
		cfg.ServerID = cfg.Name
	}
	if cfg.Name == "" {
		cfg.Name = cfg.ServerID
	}
	if cfg.Host == "" || cfg.User == "" {
		return nil, errors.New("node: ssh host and user are required")
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		cfg.Port = defaultSSHPort
	}
	if len(cfg.PrivateKey) == 0 {
		return nil, errors.New("node: ssh private key is required")
	}
	signer, err := ssh.ParsePrivateKey(cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("node: parse ssh private key: %w", err)
	}
	hostKey, err := sshHostKeyCallback(cfg.KnownHostsPath, cfg.HostKeyFingerprint)
	if err != nil {
		return nil, err
	}
	if cfg.DockerSocketPath == "" {
		cfg.DockerSocketPath = remoteDockerSocket
	}
	if cfg.CaddySocketPath == "" {
		cfg.CaddySocketPath = caddy.DefaultSocketPath
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = defaultSSHDialTimeout
	}
	if cfg.KeepAliveInterval <= 0 {
		cfg.KeepAliveInterval = defaultKeepAlive
	}
	root := cfg.RootCtx
	if root == nil {
		root = context.Background()
	}
	ctx, cancel := context.WithCancel(root)
	n := &SSHNode{
		cfg: cfg, signer: signer, hostKey: hostKey,
		ctx: ctx, cancel: cancel,
		client: &ssh.ClientConfig{
			User:            cfg.User,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: hostKey,
			Timeout:         cfg.DialTimeout,
		},
	}
	n.dockerHTTP = newTunnelHTTPClient(n.dialUnix, cfg.DockerSocketPath, 2*time.Minute)
	n.caddyHTTP = newTunnelHTTPClient(n.dialUnix, cfg.CaddySocketPath, 10*time.Second)
	return n, nil
}

func sshHostKeyCallback(knownHostsPath, fingerprint string) (ssh.HostKeyCallback, error) {
	fingerprint = strings.TrimSpace(fingerprint)
	if fingerprint != "" {
		want := strings.ToLower(fingerprint)
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			got := ssh.FingerprintSHA256(key)
			sum := sha256.Sum256(key.Marshal())
			gotHex := hex.EncodeToString(sum[:])
			wantRaw := strings.TrimPrefix(want, "sha256:")
			wantHex := strings.ReplaceAll(wantRaw, ":", "")
			gotRaw := strings.TrimPrefix(strings.ToLower(got), "sha256:")
			if strings.EqualFold(got, fingerprint) ||
				strings.EqualFold(gotHex, wantHex) ||
				strings.EqualFold(gotRaw, wantRaw) {
				return nil
			}
			return fmt.Errorf("node: ssh host key mismatch for %s: got %s", hostname, got)
		}, nil
	}
	knownHostsPath = strings.TrimSpace(knownHostsPath)
	if knownHostsPath == "" {
		return nil, errors.New("node: ssh known_hosts path or host key fingerprint is required")
	}
	callback, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("node: load known_hosts: %w", err)
	}
	return callback, nil
}

// DockerHTTPClient returns the pooled Docker HTTP client for this SSH node.
func (n *SSHNode) DockerHTTPClient() *http.Client { return n.dockerHTTP }

// CaddyHTTPClient returns the pooled Caddy HTTP client for this SSH node.
func (n *SSHNode) CaddyHTTPClient() *http.Client { return n.caddyHTTP }

func (n *SSHNode) dialUnix(ctx context.Context, path string) (net.Conn, error) {
	allowed := path == n.cfg.DockerSocketPath || path == n.cfg.CaddySocketPath
	if !allowed {
		return nil, fmt.Errorf("node: ssh socket path %q is not allowlisted", path)
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		entry, err := n.ensureEntry(ctx)
		if err != nil {
			return nil, err
		}
		type result struct {
			conn net.Conn
			err  error
		}
		ch := make(chan result, 1)
		go func() {
			conn, err := entry.client.Dial("unix", path)
			ch <- result{conn: conn, err: err}
		}()
		select {
		case res := <-ch:
			if res.err == nil {
				return res.conn, nil
			}
			lastErr = res.err
			n.dropEntry(entry)
		case <-ctx.Done():
			// Close the pooled client to unblock the pending channel dial and
			// avoid leaking the helper goroutine on caller cancellation.
			n.dropEntry(entry)
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("node: ssh dial %s: %w", path, lastErr)
}

func (n *SSHNode) ensureEntry(ctx context.Context) (*sshEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil, errors.New("node: ssh client is closed")
	}
	if n.entry != nil {
		entry := n.entry
		n.mu.Unlock()
		return entry, nil
	}
	n.mu.Unlock()

	addr := net.JoinHostPort(n.cfg.Host, strconv.Itoa(n.cfg.Port))
	dialer := net.Dialer{Timeout: n.cfg.DialTimeout, KeepAlive: 30 * time.Second}
	raw, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("node: dial ssh %s: %w", addr, err)
	}
	// Bound the handshake independently of the caller context; the watcher
	// below closes raw as soon as ctx is canceled or its deadline expires.
	_ = raw.SetDeadline(time.Now().Add(n.cfg.DialTimeout))
	handshakeDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = raw.Close()
		case <-handshakeDone:
		}
	}()
	conn, chans, reqs, err := ssh.NewClientConn(raw, addr, n.client)
	close(handshakeDone)
	if err != nil {
		_ = raw.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("node: ssh handshake %s: %w", addr, ctxErr)
		}
		return nil, fmt.Errorf("node: ssh handshake %s: %w", addr, err)
	}
	_ = raw.SetDeadline(time.Time{})
	client := ssh.NewClient(conn, chans, reqs)
	entry := &sshEntry{client: client, stop: make(chan struct{})}

	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		_ = client.Close()
		return nil, errors.New("node: ssh client is closed")
	}
	if n.entry != nil {
		existing := n.entry
		n.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	n.entry = entry
	n.mu.Unlock()
	n.startKeepAlive(entry)
	return entry, nil
}

func (n *SSHNode) startKeepAlive(entry *sshEntry) {
	go func() {
		ticker := time.NewTicker(n.cfg.KeepAliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-n.ctx.Done():
				n.dropEntry(entry)
				return
			case <-entry.stop:
				return
			case <-ticker.C:
				if _, _, err := entry.client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
					n.dropEntry(entry)
					return
				}
			}
		}
	}()
}

func (n *SSHNode) dropEntry(entry *sshEntry) {
	if entry == nil {
		return
	}
	n.mu.Lock()
	if n.entry == entry {
		n.entry = nil
	}
	n.mu.Unlock()
	entry.stopOnce.Do(func() { close(entry.stop) })
	_ = entry.client.Close()
}

// Health verifies the pooled SSH connection (reconnecting when dropped).
func (n *SSHNode) Health(ctx context.Context) (NodeStatus, error) {
	entry, err := n.ensureEntry(ctx)
	if err != nil {
		return statusFor(n.cfg.ServerID, n.cfg.Name, db.ServerModeSSH, db.ServerStatusOffline, err)
	}
	if _, _, err := entry.client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
		n.dropEntry(entry)
		return statusFor(n.cfg.ServerID, n.cfg.Name, db.ServerModeSSH, db.ServerStatusOffline, err)
	}
	return statusFor(n.cfg.ServerID, n.cfg.Name, db.ServerModeSSH, db.ServerStatusOnline, nil)
}

// Close tears down the pooled SSH connection and idle HTTP transports.
func (n *SSHNode) Close() error {
	if n == nil {
		return nil
	}
	var err error
	n.once.Do(func() {
		n.cancel()
		n.mu.Lock()
		n.closed = true
		entry := n.entry
		n.entry = nil
		n.mu.Unlock()
		if entry != nil {
			entry.stopOnce.Do(func() { close(entry.stop) })
			err = entry.client.Close()
		}
		n.dockerHTTP.CloseIdleConnections()
		n.caddyHTTP.CloseIdleConnections()
	})
	return err
}
