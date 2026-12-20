package node

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/db"
)

// GenerateJoinToken returns a one-time/rotatable join token and its SHA-256
// hash. Only the hash is stored in SQLite.
func GenerateJoinToken() (string, []byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, fmt.Errorf("node: generate join token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	return token, HashJoinToken(token), nil
}

// HashJoinToken returns the SHA-256 digest stored for token validation.
func HashJoinToken(token string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return sum[:]
}

// AgentNode is the control-plane side of an outbound reverse tunnel. HTTP
// dials open yamux streams carrying only a Docker or Caddy target byte; the
// worker resolves those fixed targets to allowlisted local Unix sockets.
type AgentNode struct {
	serverID string
	name     string
	session  *yamux.Session

	dockerHTTP *http.Client
	caddyHTTP  *http.Client

	closeOnce sync.Once
}

// NewAgentNode wraps an established yamux server session.
func NewAgentNode(serverID, name string, session *yamux.Session) *AgentNode {
	n := &AgentNode{serverID: serverID, name: name, session: session}
	n.dockerHTTP = newTunnelHTTPClient(n.dialTarget, "", 2*time.Minute)
	n.caddyHTTP = newTunnelHTTPClient(n.dialTarget, "", 10*time.Second)
	// target-specific transports use fixed target bytes below
	n.dockerHTTP.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return n.openStream(ctx, targetDocker)
	}
	n.caddyHTTP.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return n.openStream(ctx, targetCaddy)
	}
	return n
}

// NewAgentNodeConn initializes a yamux server session over an accepted
// WebSocket connection and wraps it as an AgentNode.
func NewAgentNodeConn(conn net.Conn, serverID, name string) (*AgentNode, *yamux.Session, error) {
	if conn == nil {
		return nil, nil, errors.New("node: agent connection is required")
	}
	session, err := yamux.Server(conn, yamuxConfig())
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("node: start agent yamux session: %w", err)
	}
	return NewAgentNode(serverID, name, session), session, nil
}

func (n *AgentNode) dialTarget(ctx context.Context, path string) (net.Conn, error) {
	// This function is replaced immediately in NewAgentNode. It exists so
	// callers can never pass an arbitrary target path.
	return nil, errors.New("node: agent target not selected")
}

func (n *AgentNode) openStream(_ context.Context, target byte) (net.Conn, error) {
	if n == nil || n.session == nil || n.session.IsClosed() {
		return nil, fmt.Errorf("%w: agent session is closed", ErrUnavailable)
	}
	stream, err := n.session.OpenStream()
	if err != nil {
		return nil, fmt.Errorf("node: open agent stream: %w", err)
	}
	if _, err := stream.Write([]byte{target}); err != nil {
		_ = stream.Close()
		return nil, fmt.Errorf("node: write agent target: %w", err)
	}
	return stream, nil
}

// DockerHTTPClient returns the Docker HTTP client tunneled to the worker.
func (n *AgentNode) DockerHTTPClient() *http.Client { return n.dockerHTTP }

// CaddyHTTPClient returns the Caddy HTTP client tunneled to the worker.
func (n *AgentNode) CaddyHTTPClient() *http.Client { return n.caddyHTTP }

// Done closes when the underlying yamux session ends.
func (n *AgentNode) Done() <-chan struct{} {
	if n == nil || n.session == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return n.session.CloseChan()
}

// Health reports whether the reverse tunnel session is still open.
func (n *AgentNode) Health(ctx context.Context) (NodeStatus, error) {
	if err := ctx.Err(); err != nil {
		return statusFor(n.serverID, n.name, db.ServerModeAgent, db.ServerStatusOffline, err)
	}
	if n == nil || n.session == nil || n.session.IsClosed() {
		return statusFor(n.serverID, n.name, db.ServerModeAgent, db.ServerStatusOffline,
			errors.New("agent session is closed"))
	}
	return statusFor(n.serverID, n.name, db.ServerModeAgent, db.ServerStatusOnline, nil)
}

// Close closes the yamux session and idle HTTP connections.
func (n *AgentNode) Close() error {
	if n == nil {
		return nil
	}
	var err error
	n.closeOnce.Do(func() {
		if n.session != nil {
			err = n.session.Close()
		}
		if n.dockerHTTP != nil {
			n.dockerHTTP.CloseIdleConnections()
		}
		if n.caddyHTTP != nil {
			n.caddyHTTP.CloseIdleConnections()
		}
	})
	return err
}

// WebSocketNetConn adapts a Gorilla WebSocket to net.Conn for yamux.
type WebSocketNetConn struct {
	ws        *websocket.Conn
	readMu    sync.Mutex
	reader    io.Reader
	writeMu   sync.Mutex
	closeOnce sync.Once
}

// NewWebSocketConn wraps an upgraded WebSocket connection.
func NewWebSocketConn(ws *websocket.Conn) *WebSocketNetConn {
	return &WebSocketNetConn{ws: ws}
}

func (c *WebSocketNetConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for {
		if c.reader == nil {
			typ, reader, err := c.ws.NextReader()
			if err != nil {
				return 0, err
			}
			if typ != websocket.BinaryMessage && typ != websocket.TextMessage {
				continue
			}
			c.reader = reader
		}
		n, err := c.reader.Read(p)
		if err == io.EOF {
			c.reader = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		if n > 0 && err != nil {
			c.reader = nil
			return n, err
		}
		return n, err
	}
}

func (c *WebSocketNetConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.ws.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *WebSocketNetConn) Close() error {
	var err error
	c.closeOnce.Do(func() { err = c.ws.Close() })
	return err
}

func (c *WebSocketNetConn) LocalAddr() net.Addr  { return c.ws.LocalAddr() }
func (c *WebSocketNetConn) RemoteAddr() net.Addr { return c.ws.RemoteAddr() }
func (c *WebSocketNetConn) SetDeadline(t time.Time) error {
	if err := c.ws.SetReadDeadline(t); err != nil {
		return err
	}
	return c.ws.SetWriteDeadline(t)
}
func (c *WebSocketNetConn) SetReadDeadline(t time.Time) error  { return c.ws.SetReadDeadline(t) }
func (c *WebSocketNetConn) SetWriteDeadline(t time.Time) error { return c.ws.SetWriteDeadline(t) }

// AgentOptions configures the worker-side agent command.
type AgentOptions struct {
	JoinToken       string
	ControlPlaneURL string
	DockerSocket    string
	CaddySocket     string
	Dialer          *websocket.Dialer
	Logger          *slog.Logger
	MinBackoff      time.Duration
	MaxBackoff      time.Duration
}

type permanentAgentError struct{ err error }

func (e *permanentAgentError) Error() string { return e.err.Error() }
func (e *permanentAgentError) Unwrap() error { return e.err }

// RunAgent dials the control plane outbound over WebSocket/tunnel, serves
// allowlisted Docker and Caddy streams through yamux, and reconnects with
// exponential backoff after a dropped connection.
func RunAgent(ctx context.Context, opts AgentOptions) error {
	opts.JoinToken = strings.TrimSpace(opts.JoinToken)
	opts.ControlPlaneURL = strings.TrimSpace(opts.ControlPlaneURL)
	if opts.JoinToken == "" {
		return errors.New("agent: --join token is required")
	}
	if opts.ControlPlaneURL == "" {
		return errors.New("agent: --control-plane URL is required")
	}
	if opts.DockerSocket == "" {
		opts.DockerSocket = "/var/run/docker.sock"
	}
	if opts.CaddySocket == "" {
		opts.CaddySocket = caddy.DefaultSocketPath
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = time.Second
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = 30 * time.Second
	}
	wsURL, err := agentWebSocketURL(opts.ControlPlaneURL)
	if err != nil {
		return err
	}
	backoff := opts.MinBackoff
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		err := runAgentOnce(ctx, wsURL, opts)
		if err == nil {
			if ctx.Err() != nil {
				return nil
			}
			err = errors.New("agent: tunnel disconnected")
		}
		var permanent *permanentAgentError
		if errors.As(err, &permanent) {
			return permanent.err
		}
		opts.Logger.Warn("agent tunnel disconnected; reconnecting", "backoff", backoff, "err", err)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff *= 2
		if backoff > opts.MaxBackoff {
			backoff = opts.MaxBackoff
		}
	}
}

func agentWebSocketURL(control string) (string, error) {
	raw := strings.TrimSpace(control)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("agent: invalid control plane URL %q", control)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("agent: control plane URL must use http, https, ws or wss")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/api/agent/connect"
	} else if !strings.HasSuffix(u.Path, "/api/agent/connect") {
		u.Path = strings.TrimRight(u.Path, "/") + "/api/agent/connect"
	}
	u.RawQuery = ""
	return u.String(), nil
}

func runAgentOnce(ctx context.Context, wsURL string, opts AgentOptions) error {
	dialer := opts.Dialer
	if dialer == nil {
		dialer = &websocket.Dialer{
			HandshakeTimeout: 10 * time.Second,
			Proxy:            http.ProxyFromEnvironment,
		}
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+opts.JoinToken)
	headers.Set("User-Agent", "drydock-agent/1")
	ws, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			_ = resp.Body.Close()
			message := strings.TrimSpace(string(body))
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				return &permanentAgentError{err: fmt.Errorf("agent: join token rejected (%d): %s", resp.StatusCode, message)}
			}
			return fmt.Errorf("agent: connect %d: %s: %w", resp.StatusCode, message, err)
		}
		return fmt.Errorf("agent: connect: %w", err)
	}
	conn := NewWebSocketConn(ws)
	session, err := yamux.Client(conn, yamuxConfig())
	if err != nil {
		_ = ws.Close()
		return fmt.Errorf("agent: start yamux client: %w", err)
	}
	defer session.Close()
	opts.Logger.Info("agent tunnel connected", "control_plane", wsURL)
	return serveAgentSession(ctx, session, opts.DockerSocket, opts.CaddySocket)
}

func serveAgentSession(ctx context.Context, session *yamux.Session, dockerSocket, caddySocket string) error {
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
		case <-stopWatch:
		}
	}()
	for {
		stream, err := session.AcceptStream()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("agent: accept stream: %w", err)
		}
		go proxyAgentStream(stream, dockerSocket, caddySocket)
	}
}

func proxyAgentStream(stream *yamux.Stream, dockerSocket, caddySocket string) {
	defer stream.Close()
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	var target [1]byte
	if _, err := io.ReadFull(stream, target[:]); err != nil {
		return
	}
	_ = stream.SetReadDeadline(time.Time{})
	var socketPath string
	switch target[0] {
	case targetDocker:
		socketPath = dockerSocket
	case targetCaddy:
		socketPath = caddySocket
	default:
		// Unknown target bytes are rejected; paths never come from the stream.
		return
	}
	if strings.TrimSpace(socketPath) == "" {
		return
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.Dial("unix", socketPath)
	if err != nil {
		return
	}
	defer conn.Close()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(conn, stream)
		_ = conn.Close()
		close(done)
	}()
	_, _ = io.Copy(stream, conn)
	_ = stream.Close()
	<-done
}

func yamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 10 * time.Second
	cfg.LogOutput = io.Discard
	return cfg
}
