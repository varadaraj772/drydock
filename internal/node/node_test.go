package node

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ddnode-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func startUnixHTTP(t *testing.T, path string, handler http.HandlerFunc) {
	t.Helper()
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
		_ = os.Remove(path)
	})
}

func TestLocalNodePassthroughAndHealth(t *testing.T) {
	dir := shortSocketDir(t)
	dockerSock := filepath.Join(dir, "docker.sock")
	caddySock := filepath.Join(dir, "caddy.sock")
	startUnixHTTP(t, dockerSock, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "OK")
	})
	startUnixHTTP(t, caddySock, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	})
	localHypervisor := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", dockerSock)
		},
	}
	dockerClient, err := docker.NewFromHTTPClient(&http.Client{Transport: localHypervisor, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer dockerClient.Close()
	caddyClient := caddy.New(caddySock)
	local := NewLocalNode("local", "local", dockerClient, caddyClient)
	if local.DockerHTTPClient() == nil || local.CaddyHTTPClient() == nil {
		t.Fatal("local node did not expose both HTTP clients")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://docker/_ping", nil)
	resp, err := local.DockerHTTPClient().Do(req)
	if err != nil {
		t.Fatalf("docker passthrough request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("docker passthrough status = %d", resp.StatusCode)
	}
	req, _ = http.NewRequestWithContext(context.Background(), http.MethodGet, "http://caddy/config/", nil)
	resp, err = local.CaddyHTTPClient().Do(req)
	if err != nil {
		t.Fatalf("caddy passthrough request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("caddy passthrough status = %d", resp.StatusCode)
	}
	status, err := local.Health(context.Background())
	if err != nil {
		t.Fatalf("local health: %v", err)
	}
	if status.Status != db.ServerStatusOnline || status.Mode != db.ServerModeLocal {
		t.Fatalf("local status = %+v", status)
	}
	if err := local.Close(); err != nil {
		t.Fatalf("local close: %v", err)
	}
	if err := local.Close(); err != nil {
		t.Fatalf("local second close: %v", err)
	}
}

type mockSSHServer struct {
	listener     net.Listener
	hostSigner   ssh.Signer
	clientPublic ssh.PublicKey
	hostKey      ssh.PublicKey
	serveConn    func(net.Conn)
	served       atomic.Int32
	mu           sync.Mutex
	conns        []*ssh.ServerConn
}

func startMockSSHServer(t *testing.T, closeFirst bool) *mockSSHServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mock := &mockSSHServer{listener: listener, hostSigner: hostSigner, clientPublic: clientSigner.PublicKey(), hostKey: hostSigner.PublicKey()}
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if key != nil {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("missing client key")
		},
	}
	config.AddHostKey(hostSigner)
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				serverConn, chans, reqs, err := ssh.NewServerConn(raw, config)
				if err != nil {
					_ = raw.Close()
					return
				}
				mock.served.Add(1)
				mock.mu.Lock()
				mock.conns = append(mock.conns, serverConn)
				mock.mu.Unlock()
				go ssh.DiscardRequests(reqs)
				for newChannel := range chans {
					if newChannel.ChannelType() != "direct-streamlocal@openssh.com" {
						_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					path, err := parseStreamLocalPath(newChannel.ExtraData())
					if err != nil {
						_ = newChannel.Reject(ssh.ConnectionFailed, err.Error())
						continue
					}
					channel, channelReqs, err := newChannel.Accept()
					if err != nil {
						continue
					}
					go ssh.DiscardRequests(channelReqs)
					go func() {
						serveMockTunnelHTTP(channel, path)
						_ = channel.Close()
						if closeFirst && mock.served.Load() == 1 {
							go func() {
								time.Sleep(30 * time.Millisecond)
								_ = serverConn.Close()
							}()
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mock.mu.Lock()
		for _, conn := range mock.conns {
			_ = conn.Close()
		}
		mock.mu.Unlock()
	})
	return mock
}

func parseStreamLocalPath(extra []byte) (string, error) {
	if len(extra) < 4 {
		return "", errors.New("short streamlocal payload")
	}
	length := binary.BigEndian.Uint32(extra[:4])
	if int(length) > len(extra)-4 {
		return "", errors.New("invalid streamlocal path length")
	}
	return string(extra[4 : 4+length]), nil
}

func serveMockTunnelHTTP(channel ssh.Channel, path string) {
	reader := bufio.NewReader(channel)
	// Consume the HTTP request headers before responding.
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	body := "OK"
	if strings.Contains(path, "caddy") {
		body = `{"apps":{}}`
	}
	_, _ = fmt.Fprintf(channel, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

func sshTestKeyPEM(t *testing.T) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func TestSSHNodeHTTPOverUnixSocketsAndReconnect(t *testing.T) {
	mock := startMockSSHServer(t, true)
	addr := mock.listener.Addr().String()
	host, portText, _ := net.SplitHostPort(addr)
	var port int
	_, _ = fmt.Sscanf(portText, "%d", &port)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sshNode, err := NewSSHNode(SSHConfig{
		ServerID: "srv_ssh", Name: "edge-ssh", Host: host, Port: port, User: "tester",
		PrivateKey: sshTestKeyPEM(t), HostKeyFingerprint: ssh.FingerprintSHA256(mock.hostKey),
		DockerSocketPath: "/mock/docker.sock", CaddySocketPath: "/mock/caddy.sock",
		RootCtx: ctx, DialTimeout: 2 * time.Second, KeepAliveInterval: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sshNode.Close()
	dockerClient, err := docker.NewFromHTTPClient(sshNode.DockerHTTPClient())
	if err != nil {
		t.Fatal(err)
	}
	if err := dockerClient.Ping(context.Background()); err != nil {
		t.Fatalf("docker ping over ssh unix socket: %v", err)
	}
	caddyClient := caddy.NewWithHTTPClient(sshNode.CaddyHTTPClient())
	if err := caddyClient.Ping(context.Background()); err != nil {
		t.Fatalf("caddy ping over ssh unix socket: %v", err)
	}
	status, err := sshNode.Health(context.Background())
	if err != nil || status.Status != db.ServerStatusOnline || status.Mode != db.ServerModeSSH {
		t.Fatalf("ssh health = %+v err=%v", status, err)
	}
	if mock.served.Load() != 1 {
		t.Fatalf("ssh server connections = %d, want 1 pooled connection", mock.served.Load())
	}
	// The mock closes the first SSH connection after its first channel. The
	// pooled client must transparently reconnect on the next request.
	time.Sleep(60 * time.Millisecond)
	if err := dockerClient.Ping(context.Background()); err != nil {
		t.Fatalf("docker ping after ssh drop: %v", err)
	}
	if mock.served.Load() < 2 {
		t.Fatalf("ssh client did not reconnect (connections=%d)", mock.served.Load())
	}
	// Drop the replacement connection too and confirm repeated reconnects stay clean.
	mock.mu.Lock()
	lastConn := mock.conns[len(mock.conns)-1]
	mock.mu.Unlock()
	_ = lastConn.Close()
	time.Sleep(30 * time.Millisecond)
	if err := dockerClient.Ping(context.Background()); err != nil {
		t.Fatalf("docker ping after second ssh drop: %v", err)
	}
	if mock.served.Load() < 3 {
		t.Fatalf("ssh client did not reconnect twice (connections=%d)", mock.served.Load())
	}
}

func TestSSHNodeRejectsUnknownKnownHost(t *testing.T) {
	mock := startMockSSHServer(t, false)
	host, portText, _ := net.SplitHostPort(mock.listener.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portText, "%d", &port)
	// known_hosts pins a different host key for this host/port.
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherSigner, err := ssh.NewSignerFromKey(otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(mock.listener.Addr().String())}, otherSigner.PublicKey())
	if err := os.WriteFile(knownHosts, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	node, err := NewSSHNode(SSHConfig{
		ServerID: "srv_unknown", Name: "unknown-host", Host: host, Port: port,
		User: "tester", PrivateKey: sshTestKeyPEM(t), KnownHostsPath: knownHosts,
		DockerSocketPath: "/mock/docker.sock", CaddySocketPath: "/mock/caddy.sock",
		DialTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if _, err := node.Health(context.Background()); err == nil {
		t.Fatal("SSH node accepted an unknown/mismatched known_hosts key")
	}
}

func TestSSHNodeRespectsContextCancellationAndTimeout(t *testing.T) {
	// A TCP listener that accepts connections but never sends an SSH banner
	// simulates a stalled remote server during handshake.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var connMu sync.Mutex
	var stalledConns []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connMu.Lock()
			stalledConns = append(stalledConns, conn)
			connMu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		connMu.Lock()
		for _, conn := range stalledConns {
			_ = conn.Close()
		}
		connMu.Unlock()
	})
	host, portText, _ := net.SplitHostPort(listener.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portText, "%d", &port)
	base := SSHConfig{
		ServerID: "srv_stall", Name: "stalled", Host: host, Port: port, User: "tester",
		PrivateKey: sshTestKeyPEM(t), HostKeyFingerprint: "SHA256:unused-for-stalled-handshake",
		DockerSocketPath: "/mock/docker.sock", CaddySocketPath: "/mock/caddy.sock",
		DialTimeout: 5 * time.Second,
	}
	node, err := NewSSHNode(base)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	baselineGoroutines := runtime.NumGoroutine()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	start := time.Now()
	_, err = node.Health(ctx)
	cancel()
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled handshake error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("context cancellation took %s, want bounded under 1s", elapsed)
	}

	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	if _, err := node.Health(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled handshake error = %v, want context canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("pre-canceled health took %s", elapsed)
	}

	timeoutNode, err := NewSSHNode(base)
	if err != nil {
		t.Fatal(err)
	}
	timeoutNode.cfg.DialTimeout = 150 * time.Millisecond
	defer timeoutNode.Close()
	start = time.Now()
	if _, err := timeoutNode.Health(context.Background()); err == nil {
		t.Fatal("stalled SSH handshake with dial timeout succeeded")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("bounded dial timeout took %s", elapsed)
	}
	// Allow handshake watcher goroutines to exit before checking for leaks.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && runtime.NumGoroutine() > baselineGoroutines+4 {
		time.Sleep(10 * time.Millisecond)
	}
	if current := runtime.NumGoroutine(); current > baselineGoroutines+6 {
		t.Fatalf("stalled SSH attempts leaked goroutines: before=%d after=%d", baselineGoroutines, current)
	}
}

func TestSSHKeyEncryptedAndNeverInErrorsOrRedaction(t *testing.T) {
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	key := make([]byte, crypto.KeySize)
	_, _ = rand.Read(key)
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	rawSecret := "TOP-SECRET-INVALID-SSH-KEY-MATERIAL"
	sealed, err := secretManager.SealInstance(secrets.ServerSSHKeyName("srv_bad"), secrets.ServerSSHKeyKind, []byte(rawSecret))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), rawSecret) {
		t.Fatal("sealed SSH key contains plaintext")
	}
	if err := database.CreateServer(context.Background(), &db.Server{
		ID: "srv_bad", Name: "bad-ssh", Mode: db.ServerModeSSH, Host: "127.0.0.1",
		SSHPort: 22, SSHUser: "root", SSHKeyEnc: sealed, Status: db.ServerStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	if err := secretManager.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerOptions{
		DB: database, Secrets: secretManager,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer manager.Close()
	client, err := manager.Get(context.Background(), "srv_bad")
	if err == nil || client != nil {
		t.Fatalf("invalid encrypted SSH key created client=%v err=%v", client, err)
	}
	if strings.Contains(err.Error(), rawSecret) {
		t.Fatalf("SSH key leaked in manager error: %v", err)
	}
	if redacted := secretManager.Redactor().RedactString("ssh error with key " + rawSecret); strings.Contains(redacted, rawSecret) {
		t.Fatalf("SSH key leaked through redactor: %q", redacted)
	}
}

func TestSSHHostKeyVerificationAlternatives(t *testing.T) {
	mock := startMockSSHServer(t, false)
	host, portText, _ := net.SplitHostPort(mock.listener.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portText, "%d", &port)
	ctx := context.Background()
	base := SSHConfig{
		ServerID: "srv_verify", Name: "verify", Host: host, Port: port, User: "tester",
		PrivateKey: sshTestKeyPEM(t), DockerSocketPath: "/mock/docker.sock",
		CaddySocketPath: "/mock/caddy.sock", RootCtx: ctx, DialTimeout: 2 * time.Second,
	}
	bad := base
	bad.HostKeyFingerprint = "SHA256:definitely-wrong"
	badNode, err := NewSSHNode(bad)
	if err != nil {
		t.Fatal(err)
	}
	defer badNode.Close()
	if _, err := badNode.Health(ctx); err == nil {
		t.Fatal("SSH host key mismatch was accepted")
	}

	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(mock.listener.Addr().String())}, mock.hostKey)
	if err := os.WriteFile(knownHosts, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := base
	good.KnownHostsPath = knownHosts
	goodNode, err := NewSSHNode(good)
	if err != nil {
		t.Fatal(err)
	}
	defer goodNode.Close()
	if _, err := goodNode.Health(ctx); err != nil {
		t.Fatalf("known_hosts verified ssh node health: %v", err)
	}
}

func TestAgentYamuxBidirectionalAndAllowlist(t *testing.T) {
	dir := shortSocketDir(t)
	dockerSock := filepath.Join(dir, "docker.sock")
	caddySock := filepath.Join(dir, "caddy.sock")
	startUnixHTTP(t, dockerSock, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		_, _ = io.WriteString(w, "docker-ok")
	})
	startUnixHTTP(t, caddySock, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"caddy":"ok"}`)
	})
	thirdSock := filepath.Join(dir, "third.sock")
	var thirdHits atomic.Int32
	startUnixHTTP(t, thirdSock, func(w http.ResponseWriter, r *http.Request) {
		thirdHits.Add(1)
		_, _ = io.WriteString(w, "third")
	})
	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var tcpHits atomic.Int32
	go func() {
		for {
			conn, err := tcpListener.Accept()
			if err != nil {
				return
			}
			tcpHits.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = tcpListener.Close() })
	agentCh := make(chan *AgentNode, 1)
	// Keep a concrete session channel using a small holder to avoid exposing yamux here.
	type sessionWrapper struct {
		open func() (io.ReadWriteCloser, error)
	}
	sessionHolder := make(chan *sessionWrapper, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn := NewWebSocketConn(ws)
		agent, session, err := NewAgentNodeConn(conn, "srv_agent", "agent-worker")
		if err != nil {
			_ = ws.Close()
			return
		}
		sessionHolder <- &sessionWrapper{open: func() (io.ReadWriteCloser, error) {
			stream, err := session.OpenStream()
			if err != nil {
				return nil, err
			}
			return stream, nil
		}}
		agentCh <- agent
		<-session.CloseChan()
		_ = agent.Close()
	}))
	defer control.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workerErr := make(chan error, 1)
	go func() {
		workerErr <- RunAgent(ctx, AgentOptions{
			JoinToken: "join-token", ControlPlaneURL: control.URL,
			DockerSocket: dockerSock, CaddySocket: caddySock,
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
			MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		})
	}()
	var agent *AgentNode
	select {
	case agent = <-agentCh:
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not connect")
	}
	var wrapper *sessionWrapper
	select {
	case wrapper = <-sessionHolder:
	case <-time.After(2 * time.Second):
		t.Fatal("agent session not captured")
	}
	status, err := agent.Health(context.Background())
	if err != nil || status.Status != db.ServerStatusOnline {
		t.Fatalf("agent health = %+v err=%v", status, err)
	}

	// Concurrent requests exercise yamux stream multiplexing.
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://docker/_ping", nil)
			resp, err := agent.DockerHTTPClient().Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || string(body) != "docker-ok" {
				errCh <- fmt.Errorf("unexpected docker response %d %q", resp.StatusCode, body)
			}
		}()
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://caddy/config/", nil)
			resp, err := agent.CaddyHTTPClient().Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "caddy") {
				errCh <- fmt.Errorf("unexpected caddy response %d %q", resp.StatusCode, body)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("multiplexed agent request failed: %v", err)
	}

	// Unknown target bytes and forged paths are rejected; neither a third
	// non-allowlisted Unix socket nor an arbitrary TCP target is contacted.
	rejectPayload := func(payload []byte) {
		rawStream, err := wrapper.open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawStream.Write(payload); err != nil {
			t.Fatal(err)
		}
		_ = rawStream.(interface{ SetReadDeadline(time.Time) error }).SetReadDeadline(time.Now().Add(time.Second))
		data, err := io.ReadAll(rawStream)
		_ = rawStream.Close()
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				t.Fatal("worker kept invalid target stream open")
			}
		}
		if len(data) != 0 {
			t.Fatalf("invalid target stream returned %q", data)
		}
	}
	rejectPayload([]byte{99})
	rejectPayload(append([]byte{99}, []byte(thirdSock)...))
	rejectPayload(append([]byte{99}, []byte("tcp://"+tcpListener.Addr().String())...))
	// Even a valid Docker target byte followed by a forged TCP path only reaches
	// the configured Docker Unix socket, never the arbitrary TCP listener.
	forged, err := wrapper.open()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = forged.Write(append([]byte{targetDocker}, []byte("tcp://"+tcpListener.Addr().String()+"\n\n")...))
	_ = forged.(interface{ SetReadDeadline(time.Time) error }).SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.ReadAll(forged)
	_ = forged.Close()
	time.Sleep(50 * time.Millisecond)
	if thirdHits.Load() != 0 {
		t.Fatalf("worker contacted a non-allowlisted Unix socket %d times", thirdHits.Load())
	}
	if tcpHits.Load() != 0 {
		t.Fatalf("worker contacted an arbitrary TCP target %d times", tcpHits.Load())
	}

	cancel()
	select {
	case err := <-workerErr:
		if err != nil {
			t.Fatalf("agent worker returned error after cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("agent worker did not stop after cancel")
	}
	_ = agent.Close()
}

func TestRunAgentRejectsInvalidTokenPermanently(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "invalid join token")
	}))
	defer server.Close()
	err := RunAgent(context.Background(), AgentOptions{
		JoinToken: "bad", ControlPlaneURL: server.URL,
		DockerSocket: "/tmp/no-docker.sock", CaddySocket: "/tmp/no-caddy.sock",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil || !strings.Contains(err.Error(), "join token rejected") {
		t.Fatalf("invalid token error = %v", err)
	}
}

func TestManagerLifecycleAndRootCancellation(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	manager := NewManager(ManagerOptions{RootCtx: root, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := &db.Server{ID: "srv_agent", Name: "agent-one", Mode: db.ServerModeAgent, Status: db.ServerStatusOnline}
	if err := database.CreateServer(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	agent := &fakeNodeClient{}
	manager.Register(server.ID, agent)
	got, err := manager.Get(context.Background(), server.ID)
	if err != nil || got != agent {
		t.Fatalf("cached lookup = %v err=%v", got, err)
	}
	if status, err := got.Health(context.Background()); err != nil || status.Status != db.ServerStatusOnline {
		t.Fatalf("health = %+v err=%v", status, err)
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !agent.IsClosed() {
		time.Sleep(10 * time.Millisecond)
	}
	if !agent.IsClosed() {
		t.Fatal("root context cancellation did not close cached node clients")
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

type fakeNodeClient struct {
	mu     sync.Mutex
	closed bool
}

func (f *fakeNodeClient) DockerHTTPClient() *http.Client { return &http.Client{} }
func (f *fakeNodeClient) CaddyHTTPClient() *http.Client  { return &http.Client{} }
func (f *fakeNodeClient) Health(context.Context) (NodeStatus, error) {
	return NodeStatus{Status: db.ServerStatusOnline}, nil
}
func (f *fakeNodeClient) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}
func (f *fakeNodeClient) IsClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func TestLocalNodeResolverPassthrough(t *testing.T) {
	dir := shortSocketDir(t)
	dockerSock := filepath.Join(dir, "docker.sock")
	caddySock := filepath.Join(dir, "caddy.sock")
	startUnixHTTP(t, dockerSock, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "OK")
	})
	startUnixHTTP(t, caddySock, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	})
	dockerClient, err := docker.NewFromHTTPClient(&http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", dockerSock)
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dockerClient.Close()
	caddyClient := caddy.New(caddySock)
	local := NewLocalNode("local", "local", dockerClient, caddyClient)
	resolver := NewResolver(nil, local)
	runtime, proxy, err := resolver.ResolveNode(context.Background(), "local")
	if err != nil {
		t.Fatal(err)
	}
	if runtime != dockerClient {
		t.Fatal("local resolver did not return the existing local Docker client")
	}
	caddyProxy, ok := proxy.(*deploy.CaddyProxy)
	if !ok || caddyProxy.Client != caddyClient {
		t.Fatalf("local resolver proxy = %#v, want existing local Caddy client", proxy)
	}
	stats, err := resolver.ResolveStatsSource(context.Background(), "")
	if err != nil || stats != dockerClient {
		t.Fatalf("local stats source = %#v err=%v", stats, err)
	}
	id, err := resolver.ServerIDForInput(context.Background(), "")
	if err != nil || id != "local" {
		t.Fatalf("empty server input resolved to %q err=%v", id, err)
	}
}

func TestManagerCloseShutsDownLocalSSHAndAgentClients(t *testing.T) {
	local := NewLocalNode("local", "local", nil, nil)
	sshNode, err := NewSSHNode(SSHConfig{
		ServerID: "srv_ssh", Name: "ssh-close", Host: "127.0.0.1", Port: 22,
		User: "tester", PrivateKey: sshTestKeyPEM(t),
		HostKeyFingerprint: "SHA256:unused", DialTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	clientConn, serverConn := net.Pipe()
	clientSession, err := yamux.Client(clientConn, yamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	agentSession, err := yamux.Server(serverConn, yamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	agent := NewAgentNode("srv_agent", "agent-close", agentSession)

	manager := NewManager(ManagerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	manager.Register("local", local)
	manager.Register("srv_ssh", sshNode)
	manager.Register("srv_agent", agent)
	if _, err := manager.Get(context.Background(), "local"); err != nil {
		t.Fatalf("cached local get: %v", err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errCh <- manager.Close()
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("manager close: %v", err)
		}
	}
	local.mu.Lock()
	localClosed := local.closed
	local.mu.Unlock()
	if !localClosed {
		t.Fatal("local client was not closed")
	}
	sshNode.mu.Lock()
	sshClosed := sshNode.closed
	sshNode.mu.Unlock()
	if !sshClosed {
		t.Fatal("ssh client was not closed")
	}
	if !agentSession.IsClosed() {
		t.Fatal("agent yamux session was not closed")
	}
	select {
	case <-agent.Done():
	default:
		t.Fatal("agent Done channel not closed")
	}
	if _, err := local.Health(context.Background()); err == nil {
		t.Fatal("closed local node still reported healthy")
	}
	if _, err := sshNode.Health(context.Background()); err == nil {
		t.Fatal("closed ssh node still reported healthy")
	}
	if _, err := agent.Health(context.Background()); err == nil {
		t.Fatal("closed agent node still reported healthy")
	}
	if _, err := manager.Get(context.Background(), "local"); err == nil {
		t.Fatal("closed manager returned cached client")
	}
}
