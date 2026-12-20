package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type pruneRewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t pruneRewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Scheme = t.target.Scheme
	clone.URL.Host = t.target.Host
	return t.base.RoundTrip(clone)
}

type fakePruneAgentNode struct {
	client *http.Client
}

func (f *fakePruneAgentNode) DockerHTTPClient() *http.Client { return f.client }
func (f *fakePruneAgentNode) CaddyHTTPClient() *http.Client  { return nil }
func (f *fakePruneAgentNode) Health(context.Context) (node.NodeStatus, error) {
	return node.NodeStatus{Status: db.ServerStatusOnline}, nil
}
func (f *fakePruneAgentNode) Close() error { return nil }

func TestSystemPruneAgentUsesLiveSessionAndScopesProtection(t *testing.T) {
	var mu sync.Mutex
	var mutations []string
	dockerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			mutations = append(mutations, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/images/json"):
			_, _ = io.WriteString(w, `[
				{"Id":"sha256:local-active","RepoTags":[],"RepoDigests":[],"Size":10},
				{"Id":"sha256:remote-active","RepoTags":[],"RepoDigests":[],"Size":30},
				{"Id":"sha256:remote-dangling","RepoTags":[],"RepoDigests":[],"Size":40}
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
	dockerHTTP := &http.Client{Transport: pruneRewriteTransport{target: target, base: dockerServer.Client().Transport}}

	var nodes *node.Manager
	env := newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		nodes = node.NewManager(node.Options{
			DB: database, Secrets: manager, RootCtx: context.Background(),
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		opts.Nodes = nodes
	})
	t.Cleanup(func() { _ = nodes.Close() })
	ctx := context.Background()
	agentServer := &db.Server{ID: db.NewID("srv"), Name: "agent-live", Mode: db.ServerModeAgent, Status: db.ServerStatusOnline}
	if err := env.db.CreateServer(ctx, agentServer); err != nil {
		t.Fatal(err)
	}
	nodes.Register(agentServer.ID, &fakePruneAgentNode{client: dockerHTTP})

	localProject, err := env.db.CreateProject(ctx, "Local", "local-prune", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.CreateDeployment(ctx, &db.Deployment{
		ProjectID: localProject.ID, Status: db.DeployActive,
		ImageRef: "local:active", ImageID: "sha256:local-active",
	}); err != nil {
		t.Fatal(err)
	}
	agentProject, err := env.db.CreateProject(ctx, "Agent", "agent-prune", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	agentProject.ServerID = agentServer.ID
	if err := env.db.UpdateProject(ctx, agentProject); err != nil {
		t.Fatal(err)
	}
	if err := env.db.CreateDeployment(ctx, &db.Deployment{
		ProjectID: agentProject.ID, Status: db.DeployActive,
		ImageRef: "agent:active", ImageID: "sha256:remote-active",
	}); err != nil {
		t.Fatal(err)
	}

	rec := env.request(t, http.MethodPost, "/api/system/prune", map[string]any{
		"dry_run": true, "server": "agent-live",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("agent prune dry run = %d %s", rec.Code, rec.Body.String())
	}
	var report struct {
		DryRun           bool  `json:"dry_run"`
		ProtectedImages  int   `json:"protected_images"`
		DanglingImages   int   `json:"dangling_images"`
		ImagesRemoved    int   `json:"images_removed"`
		ReclaimableBytes int64 `json:"reclaimable_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.DryRun || report.ProtectedImages != 1 || report.DanglingImages != 2 ||
		report.ImagesRemoved != 0 || report.ReclaimableBytes != 50 {
		t.Fatalf("unexpected agent prune report: %+v", report)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(mutations) != 0 {
		t.Fatalf("dry run issued docker mutations: %v", mutations)
	}

	offline := &db.Server{ID: db.NewID("srv"), Name: "agent-offline", Mode: db.ServerModeAgent, Status: db.ServerStatusPending}
	if err := env.db.CreateServer(ctx, offline); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodPost, "/api/system/prune", map[string]any{
		"dry_run": true, "server": "agent-offline",
	})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "agent node agent-offline is offline") {
		t.Fatalf("offline agent prune = %d %s", rec.Code, rec.Body.String())
	}
}
