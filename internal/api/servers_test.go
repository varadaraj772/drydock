package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func TestServerEndpointsRedactSecretsAndRejectUnsafeDelete(t *testing.T) {
	env := newEnv(t, nil)
	rec := env.request(t, http.MethodGet, "/api/servers", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"local"`) {
		t.Fatalf("list servers = %d %s", rec.Code, rec.Body.String())
	}
	for _, forbidden := range []string{"ssh_key_encrypted", "agent_token_hash", `"ssh_key":`} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("list servers exposed %s: %s", forbidden, rec.Body.String())
		}
	}

	rec = env.request(t, http.MethodPost, "/api/servers", map[string]any{
		"name": "prod-ssh", "mode": "ssh", "host": "10.0.0.20",
		"ssh_port": 2222, "ssh_user": "deploy",
		"ssh_key":              "SUPER-SECRET-SSH-PRIVATE-KEY",
		"ssh_host_fingerprint": "SHA256:test-fingerprint",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ssh server = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SUPER-SECRET-SSH-PRIVATE-KEY") ||
		strings.Contains(rec.Body.String(), "ssh_key_encrypted") ||
		strings.Contains(rec.Body.String(), "agent_token_hash") {
		t.Fatalf("create server response leaked secret: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ssh_key_configured":true`) {
		t.Fatalf("create server missing configured flag: %s", rec.Body.String())
	}
	var sshResponse struct {
		Server struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Mode string `json:"mode"`
		} `json:"server"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sshResponse); err != nil {
		t.Fatal(err)
	}
	sshServer, err := env.db.GetServer(context.Background(), sshResponse.Server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sshServer.SSHKeyEnc), "SUPER-SECRET-SSH-PRIVATE-KEY") || len(sshServer.SSHKeyEnc) == 0 {
		t.Fatal("SSH key was not encrypted at rest")
	}
	if redacted := env.manager.Redactor().RedactString("key=SUPER-SECRET-SSH-PRIVATE-KEY"); strings.Contains(redacted, "SUPER-SECRET-SSH-PRIVATE-KEY") {
		t.Fatalf("SSH key missing from redaction index: %q", redacted)
	}

	rec = env.request(t, http.MethodPost, "/api/servers", map[string]any{
		"name": "edge-agent", "mode": "agent",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create agent server = %d %s", rec.Code, rec.Body.String())
	}
	var agentResponse struct {
		Server struct {
			ID   string `json:"id"`
			Mode string `json:"mode"`
		} `json:"server"`
		JoinToken   string `json:"join_token"`
		JoinCommand string `json:"join_command"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &agentResponse); err != nil {
		t.Fatal(err)
	}
	if agentResponse.JoinToken == "" ||
		!strings.Contains(agentResponse.JoinCommand, "drydock agent --join "+agentResponse.JoinToken) ||
		!strings.Contains(agentResponse.JoinCommand, "--control-plane") {
		t.Fatalf("agent create response = %+v", agentResponse)
	}
	agentServer, err := env.db.GetServer(context.Background(), agentResponse.Server.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(agentServer.AgentTokenHash), agentResponse.JoinToken) ||
		string(agentServer.AgentTokenHash) != string(node.HashJoinToken(agentResponse.JoinToken)) {
		t.Fatal("agent join token was not stored as its SHA-256 hash")
	}

	rec = env.request(t, http.MethodGet, "/api/servers", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list servers after create = %d", rec.Code)
	}
	for _, forbidden := range []string{
		"SUPER-SECRET-SSH-PRIVATE-KEY", agentResponse.JoinToken,
		"ssh_key_encrypted", "agent_token_hash",
	} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("GET /api/servers leaked %q: %s", forbidden, rec.Body.String())
		}
	}
	if !strings.Contains(rec.Body.String(), `"agent_token_configured":true`) ||
		!strings.Contains(rec.Body.String(), `"ssh_key_configured":true`) {
		t.Fatalf("GET /api/servers missing configured flags: %s", rec.Body.String())
	}

	// Assign a project through the project API and check safe server removal.
	rec = env.request(t, http.MethodPost, "/api/projects", map[string]any{
		"name": "Remote App", "slug": "remote-app", "host": "remote.example.com",
		"server_id": sshResponse.Server.ID,
	})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), sshResponse.Server.ID) {
		t.Fatalf("create project on server = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodDelete, "/api/servers/"+sshResponse.Server.ID, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "assigned projects") {
		t.Fatalf("delete server with project = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.db.GetServer(context.Background(), sshResponse.Server.ID); err != nil {
		t.Fatalf("server deleted despite assigned project: %v", err)
	}
	rec = env.request(t, http.MethodDelete, "/api/servers/local", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete local server = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodDelete, "/api/servers/"+agentResponse.Server.ID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete unassigned server = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.db.GetServer(context.Background(), agentResponse.Server.ID); err == nil {
		t.Fatal("deleted agent server still exists")
	}
}

func TestAgentConnectTokenValidation(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	defer cancel()
	var nodes *node.Manager
	env := newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		nodes = node.NewManager(node.Options{
			DB: database, Secrets: manager, RootCtx: root,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		opts.Nodes = nodes
	})
	t.Cleanup(func() { _ = nodes.Close() })
	rec := env.request(t, http.MethodPost, "/api/servers", map[string]any{
		"name": "agent-one", "mode": "agent",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create agent server = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Server struct {
			ID string `json:"id"`
		} `json:"server"`
		JoinToken string `json:"join_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(env.handler)
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/agent/connect"

	for _, tc := range []struct {
		name   string
		header string
	}{
		{"missing", ""},
		{"malformed scheme", "Basic abc"},
		{"missing token", "Bearer"},
		{"blank token", "Bearer    "},
		{"wrong token", "Bearer wrong-token"},
		{"malformed token", "Bearer !!!not-a-token!!!"},
		{"missing separator", "Bearer" + created.JoinToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, server.URL+"/api/agent/connect", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", resp.StatusCode)
			}
			body, _ := io.ReadAll(resp.Body)
			if !strings.Contains(string(body), "error") {
				t.Fatalf("unauthorized body = %s", body)
			}
		})
	}

	_, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer wrong-token"},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token dial err=%v resp=%v", err, resp)
	}
	if resp != nil {
		_ = resp.Body.Close()
	}

	ws, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer " + created.JoinToken},
	})
	if err != nil {
		t.Fatalf("valid token dial: %v resp=%v", err, resp)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := nodes.Lookup(created.Server.ID); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := nodes.Lookup(created.Server.ID); !ok {
		t.Fatal("agent node was not registered with manager")
	}
	if stored, err := env.db.GetServer(context.Background(), created.Server.ID); err != nil || stored.Status != db.ServerStatusOnline {
		t.Fatalf("agent server status = %+v err=%v", stored, err)
	}
	_ = ws.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := nodes.Lookup(created.Server.ID); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := nodes.Lookup(created.Server.ID); ok {
		t.Fatal("agent node remained registered after disconnect")
	}
}

func TestAgentReconnectReplacesStaleSessionsAndCleansUp(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	defer cancel()
	var nodes *node.Manager
	env := newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		nodes = node.NewManager(node.Options{
			DB: database, Secrets: manager, RootCtx: root,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		opts.Nodes = nodes
	})
	t.Cleanup(func() { _ = nodes.Close() })
	rec := env.request(t, http.MethodPost, "/api/servers", map[string]any{
		"name": "agent-reconnect", "mode": "agent",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create agent server = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Server struct {
			ID string `json:"id"`
		} `json:"server"`
		JoinToken string `json:"join_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(env.handler)
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	workerErr := make(chan error, 1)
	go func() {
		workerErr <- node.RunAgent(workerCtx, node.AgentOptions{
			JoinToken: created.JoinToken, ControlPlaneURL: server.URL,
			DockerSocket: filepath.Join(t.TempDir(), "unused-docker.sock"),
			CaddySocket:  filepath.Join(t.TempDir(), "unused-caddy.sock"),
			Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			MinBackoff:   20 * time.Millisecond, MaxBackoff: 80 * time.Millisecond,
		})
	}()
	waitForClient := func(timeout time.Duration, not node.NodeClient) node.NodeClient {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if client, ok := nodes.Lookup(created.Server.ID); ok && client != not {
				return client
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for control-plane agent registration")
		return nil
	}
	_ = waitForClient
	first, ok := nodes.Lookup(created.Server.ID)
	if !ok {
		// wait until registered
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if first, ok = nodes.Lookup(created.Server.ID); ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !ok {
		t.Fatal("agent did not register on control plane")
	}
	current := first
	for cycle := 0; cycle < 3; cycle++ {
		agent, ok := current.(*node.AgentNode)
		if !ok {
			t.Fatalf("registered client type = %T", current)
		}
		if err := agent.Close(); err != nil {
			t.Fatalf("close cycle %d: %v", cycle, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		var next node.NodeClient
		for time.Now().Before(deadline) {
			if candidate, found := nodes.Lookup(created.Server.ID); found && candidate != current {
				next = candidate
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if next == nil {
			t.Fatalf("cycle %d: agent did not reconnect", cycle)
		}
		select {
		case <-agent.Done():
		default:
			t.Fatalf("cycle %d: stale agent session was not closed", cycle)
		}
		current = next
	}
	// The token is only shown on initial creation; subsequent API listings redact it.
	rec = env.request(t, http.MethodGet, "/api/servers", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), created.JoinToken) ||
		strings.Contains(rec.Body.String(), "agent_token_hash") {
		t.Fatalf("server list leaked agent token after reconnect: %s", rec.Body.String())
	}

	workerCancel()
	select {
	case err := <-workerErr:
		if err != nil {
			t.Fatalf("worker returned error on cancellation: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("agent worker did not stop")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := nodes.Lookup(created.Server.ID); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := nodes.Lookup(created.Server.ID); ok {
		t.Fatal("agent session remained registered after worker stopped")
	}
	server.Close()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stored, err := env.db.GetServer(context.Background(), created.Server.ID)
		if err == nil && stored.Status == db.ServerStatusOffline {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stored, err := env.db.GetServer(context.Background(), created.Server.ID)
	if err != nil || stored.Status != db.ServerStatusOffline || stored.LastSeenAt.IsZero() {
		t.Fatalf("agent server final status = %+v err=%v", stored, err)
	}
	// Wait briefly for hijacked handlers and reconnect goroutines to unwind.
	time.Sleep(100 * time.Millisecond)
	if count := runtime.NumGoroutine(); count > 200 {
		t.Fatalf("goroutine count unexpectedly high after reconnect cleanup: %d", count)
	}
}
