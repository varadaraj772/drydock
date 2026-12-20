package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/auth"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type cliPruneRewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t cliPruneRewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Scheme = t.target.Scheme
	clone.URL.Host = t.target.Host
	return t.base.RoundTrip(clone)
}

type cliPruneAgentNode struct {
	client *http.Client
}

func (f *cliPruneAgentNode) DockerHTTPClient() *http.Client { return f.client }
func (f *cliPruneAgentNode) CaddyHTTPClient() *http.Client  { return nil }
func (f *cliPruneAgentNode) Health(context.Context) (node.NodeStatus, error) {
	return node.NodeStatus{Status: db.ServerStatusOnline}, nil
}
func (f *cliPruneAgentNode) Close() error { return nil }

func TestPruneCommandRoutesAgentThroughDaemonAndScopesProtection(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, make([]byte, crypto.KeySize), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	passwordHash, err := auth.HashPassword("password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateUser(ctx, "admin@example.com", "Admin", passwordHash, "admin"); err != nil {
		t.Fatal(err)
	}
	cipher, err := crypto.NewCipher(make([]byte, crypto.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	nodes := node.NewManager(node.Options{
		DB: database, Secrets: secretManager, RootCtx: context.Background(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(func() { _ = nodes.Close() })

	var requestMu sync.Mutex
	var dockerRequests []string
	dockerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestMu.Lock()
		dockerRequests = append(dockerRequests, r.Method+" "+r.URL.Path)
		requestMu.Unlock()
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/images/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/images/json"):
			_, _ = io.WriteString(w, `[
				{"Id":"sha256:local-active","RepoTags":[],"RepoDigests":[],"Size":10},
				{"Id":"sha256:local-rollback","RepoTags":[],"RepoDigests":[],"Size":20},
				{"Id":"sha256:remote-active","RepoTags":[],"RepoDigests":[],"Size":30},
				{"Id":"sha256:remote-rollback","RepoTags":[],"RepoDigests":[],"Size":40},
				{"Id":"sha256:remote-dangling","RepoTags":[],"RepoDigests":[],"Size":50}
			]`)
		case strings.Contains(r.URL.Path, "/containers/json"):
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dockerServer.Close()
	target, err := url.Parse(dockerServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	dockerHTTP := &http.Client{Transport: cliPruneRewriteTransport{target: target, base: dockerServer.Client().Transport}}

	agentServer := &db.Server{ID: db.NewID("srv"), Name: "agent-live", Mode: db.ServerModeAgent, Status: db.ServerStatusOnline}
	if err := database.CreateServer(ctx, agentServer); err != nil {
		t.Fatal(err)
	}
	nodes.Register(agentServer.ID, &cliPruneAgentNode{client: dockerHTTP})
	offlineServer := &db.Server{ID: db.NewID("srv"), Name: "agent-offline", Mode: db.ServerModeAgent, Status: db.ServerStatusPending}
	if err := database.CreateServer(ctx, offlineServer); err != nil {
		t.Fatal(err)
	}
	localProject, err := database.CreateProject(ctx, "Local", "local-prune", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetProjectPreviousHealthy(ctx, localProject.ID, "local:rollback", "sha256:local-rollback", "l1", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateDeployment(ctx, &db.Deployment{
		ProjectID: localProject.ID, Status: db.DeployActive,
		ImageRef: "local:active", ImageID: "sha256:local-active",
	}); err != nil {
		t.Fatal(err)
	}
	agentProject, err := database.CreateProject(ctx, "Agent", "agent-prune", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	agentProject.ServerID = agentServer.ID
	if err := database.UpdateProject(ctx, agentProject); err != nil {
		t.Fatal(err)
	}
	if err := database.SetProjectPreviousHealthy(ctx, agentProject.ID, "agent:rollback", "sha256:remote-rollback", "a1", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateDeployment(ctx, &db.Deployment{
		ProjectID: agentProject.ID, Status: db.DeployActive,
		ImageRef: "agent:active", ImageID: "sha256:remote-active",
	}); err != nil {
		t.Fatal(err)
	}

	apiServer, err := api.New(api.Options{
		DB: database, Secrets: secretManager, Nodes: nodes, Version: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(apiServer.Handler())
	defer server.Close()
	cfg := config.Config{DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath}
	out, err := captureStdout(t, func() error {
		return pruneCmd(cfg, []string{"--server", "agent-live", "--dry-run", "--daemon-url", server.URL})
	})
	if err != nil {
		t.Fatalf("agent prune dry run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "dangling_images=3") ||
		!strings.Contains(out, "reclaimable_bytes=80") ||
		!strings.Contains(out, "protected_images=2") {
		t.Fatalf("agent scoped prune output = %s", out)
	}
	requestMu.Lock()
	for _, req := range dockerRequests {
		if !strings.HasPrefix(req, "GET ") {
			requestMu.Unlock()
			t.Fatalf("dry run issued mutating Docker request: %s", req)
		}
	}
	dockerRequests = nil
	requestMu.Unlock()

	out, err = captureStdout(t, func() error {
		return pruneCmd(cfg, []string{"--server", "agent-live", "--daemon-url", server.URL})
	})
	if err != nil {
		t.Fatalf("agent prune execute failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "images_removed=3") ||
		!strings.Contains(out, "reclaimed_bytes=80") ||
		!strings.Contains(out, "protected_images=2") {
		t.Fatalf("agent execute prune output = %s", out)
	}
	requestMu.Lock()
	deletes := 0
	for _, req := range dockerRequests {
		if strings.HasPrefix(req, "DELETE ") && strings.Contains(req, "/images/") {
			deletes++
		}
	}
	requestMu.Unlock()
	if deletes != 3 {
		t.Fatalf("execute prune issued %d image deletes, want 3: %v", deletes, dockerRequests)
	}

	err = pruneCmd(cfg, []string{"--server", "agent-offline", "--dry-run", "--daemon-url", server.URL})
	if err == nil || !strings.Contains(err.Error(), "agent node agent-offline is offline") {
		t.Fatalf("offline agent prune error = %v", err)
	}
	err = pruneCmd(cfg, []string{"--server", "agent-live", "--dry-run", "--daemon-url", "http://127.0.0.1:1"})
	if err == nil || !strings.Contains(err.Error(), "is unavailable") || !strings.Contains(err.Error(), "drydockd") {
		t.Fatalf("unreachable daemon prune error = %v", err)
	}

	var sessions int
	if err := database.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Fatalf("ephemeral daemon sessions left behind: %d", sessions)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}
