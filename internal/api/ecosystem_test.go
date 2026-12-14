package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type activeDeployer struct {
	db *db.DB
}

func (a activeDeployer) Deploy(ctx context.Context, req deploy.Request) (*db.Deployment, error) {
	dep, err := a.db.GetDeployment(ctx, req.DeploymentID)
	if err != nil {
		return nil, err
	}
	dep.Status = db.DeployActive
	dep.ImageRef = "ghcr.io/example/api:1.0"
	if err := a.db.UpdateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	return dep, nil
}

func newEcosystemEnv(t *testing.T) *testEnv {
	t.Helper()
	return newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		opts.Registries = registry.New(database, manager)
		opts.Notifier = notify.New(database, manager, nil, nil)
	})
}

func TestRegistryEndpoints(t *testing.T) {
	env := newEcosystemEnv(t)
	rec := env.request(t, http.MethodPost, "/api/registries", map[string]any{
		"name": "ghcr", "host": "https://ghcr.io/", "username": "owner", "password": "token",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create registry = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Registry struct {
			ID                 string `json:"id"`
			Host               string `json:"host"`
			PasswordConfigured bool   `json:"password_configured"`
			Password           string `json:"password"`
		} `json:"registry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Registry.Host != "ghcr.io" || !created.Registry.PasswordConfigured {
		t.Fatalf("unexpected registry: %+v", created.Registry)
	}
	if created.Registry.Password != "" || strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("registry password leaked: %s", rec.Body.String())
	}

	rec = env.request(t, http.MethodGet, "/api/registries", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ghcr") {
		t.Fatalf("list registries = %d %s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodDelete, "/api/registries/"+created.Registry.ID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete registry = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProjectImageSource(t *testing.T) {
	env := newEcosystemEnv(t)
	rec := env.request(t, http.MethodPost, "/api/projects", map[string]any{
		"name": "API", "slug": "api", "host": "api.example.com",
		"source_type": "image", "image_ref": "ghcr.io/example/api:1.0",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Project struct {
			ID         string `json:"id"`
			SourceType string `json:"source_type"`
			ImageRef   string `json:"image_ref"`
		} `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Project.SourceType != db.SourceImage || created.Project.ImageRef != "ghcr.io/example/api:1.0" {
		t.Fatalf("unexpected project: %+v", created.Project)
	}

	rec = env.request(t, http.MethodPatch, "/api/projects/"+created.Project.ID, map[string]any{
		"name": "API", "slug": "api", "branch": "main",
		"source_type": "image", "image_ref": "ghcr.io/example/api:2.0",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update project = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "ghcr.io/example/api:2.0") {
		t.Fatalf("image ref not updated: %s", rec.Body.String())
	}
}

func TestDeployImageEndpoint(t *testing.T) {
	env := newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		opts.Pipeline = pipeline.New(pipeline.Options{
			DB: database, Secrets: manager,
			Deployer: activeDeployer{db: database},
			RootCtx:  context.Background(),
		})
	})
	rec := env.request(t, http.MethodPost, "/api/projects", map[string]any{
		"name": "Image App", "slug": "image-app", "host": "image.example.com",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodPost, "/api/projects/"+created.Project.ID+"/deploy-image", map[string]any{
		"image_ref": "ghcr.io/example/api:1.0",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("deploy image = %d %s", rec.Code, rec.Body.String())
	}
	var accepted struct {
		Deployment struct {
			ID string `json:"id"`
		} `json:"deployment"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		dep, err := env.db.GetDeployment(context.Background(), accepted.Deployment.ID)
		if err == nil && dep.Status == db.DeployActive {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	project, err := env.db.GetProject(context.Background(), created.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if project.SourceType != db.SourceImage || project.ImageRef != "ghcr.io/example/api:1.0" {
		t.Fatalf("project image source not recorded: %+v", project)
	}
}

func TestNotificationEndpoints(t *testing.T) {
	env := newEcosystemEnv(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	rec := env.request(t, http.MethodPost, "/api/notifications", map[string]any{
		"name": "slack", "kind": "slack", "url": server.URL, "enabled": true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create notification = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Notification struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			URL  string `json:"url"`
		} `json:"notification"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Notification.URL != "" || strings.Contains(rec.Body.String(), server.URL) {
		t.Fatalf("webhook URL leaked: %s", rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/api/notifications/"+created.Notification.ID+"/test", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("test notification = %d %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("webhook calls = %d, want 1", calls)
	}
	rec = env.request(t, http.MethodDelete, "/api/notifications/"+created.Notification.ID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete notification = %d %s", rec.Code, rec.Body.String())
	}
}

func TestComposePreviewEndpoint(t *testing.T) {
	env := newEcosystemEnv(t)
	compose := `services:
  web:
    image: nginx:1.27
    ports:
      - "8080:80"
    environment:
      TOKEN: hidden-value
  db:
    image: postgres:18-alpine
`
	rec := env.request(t, http.MethodPost, "/api/compose/preview", map[string]any{"compose": compose})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"source_type":"image"`) || !strings.Contains(body, `"engine":"postgres"`) {
		t.Fatalf("unexpected preview: %s", body)
	}
	if strings.Contains(body, "hidden-value") {
		t.Fatalf("preview leaked environment value: %s", body)
	}
}

func TestDomainCheckEndpointRequiresDomain(t *testing.T) {
	env := newEcosystemEnv(t)
	rec := env.request(t, http.MethodGet, "/api/domains/check", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing domain = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/api/domains/check?domain=example.invalid", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("domain check = %d %s", rec.Code, rec.Body.String())
	}
	var report map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report["domain"] != "example.invalid" {
		t.Fatalf("unexpected report: %+v", report)
	}
}
