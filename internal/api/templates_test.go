package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type templateDeployer struct {
	mu    sync.Mutex
	calls []deploy.Request
	db    *db.DB
}

func (d *templateDeployer) Deploy(ctx context.Context, req deploy.Request) (*db.Deployment, error) {
	d.mu.Lock()
	d.calls = append(d.calls, req)
	d.mu.Unlock()
	dep, err := d.db.GetDeployment(ctx, req.DeploymentID)
	if err != nil {
		return nil, err
	}
	dep.Status = db.DeployActive
	dep.ImageID = "sha256:template"
	if err := d.db.UpdateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	return dep, nil
}

func (d *templateDeployer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func (d *templateDeployer) first() deploy.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) == 0 {
		return deploy.Request{}
	}
	return d.calls[0]
}

func TestTemplateListAndGetEndpoints(t *testing.T) {
	env := newEnv(t, nil)
	rec := env.request(t, http.MethodGet, "/api/templates", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list templates = %d %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Templates []struct {
			ID             string            `json:"id"`
			Image          string            `json:"image"`
			Port           int               `json:"port"`
			CapAdd         []string          `json:"cap_add"`
			Volumes        []string          `json:"volumes"`
			RequiredAddons []string          `json:"required_addons"`
			EnvDefaults    map[string]string `json:"env_defaults"`
		} `json:"templates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Templates) != 5 {
		t.Fatalf("templates = %d, want 5", len(listed.Templates))
	}
	ids := map[string]bool{}
	for _, template := range listed.Templates {
		ids[template.ID] = true
		if template.Image == "" || template.Port <= 0 {
			t.Fatalf("incomplete template = %+v", template)
		}
		if template.ID == "uptime-kuma" {
			if len(template.CapAdd) != 3 || !containsString(template.CapAdd, "CHOWN") ||
				!containsString(template.CapAdd, "SETUID") || !containsString(template.CapAdd, "SETGID") {
				t.Fatalf("uptime-kuma api cap_add = %v", template.CapAdd)
			}
		}
	}
	for _, id := range []string{"uptime-kuma", "pocketbase", "umami", "vaultwarden", "n8n"} {
		if !ids[id] {
			t.Fatalf("missing template id %s", id)
		}
	}
	rec = env.request(t, http.MethodGet, "/api/templates/umami", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"umami"`) ||
		!strings.Contains(rec.Body.String(), `"postgres"`) {
		t.Fatalf("get template = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/api/templates/missing", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing template = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTemplateDeployEndpointTriggersPipelineAndEncryptsEnv(t *testing.T) {
	var deployer *templateDeployer
	env := newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		deployer = &templateDeployer{db: database}
		opts.Pipeline = pipeline.New(pipeline.Options{
			DB: database, Secrets: manager, Deployer: deployer,
			RootCtx: context.Background(),
		})
	})
	rec := env.request(t, http.MethodPost, "/api/templates/uptime-kuma/deploy", map[string]any{
		"name": "Uptime Demo", "domain": "uptime.example.com",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("deploy template = %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Project struct {
			ID         string `json:"id"`
			Slug       string `json:"slug"`
			SourceType string `json:"source_type"`
			ImageRef   string `json:"image_ref"`
			Route      struct {
				Host string `json:"host"`
			} `json:"route"`
			Build struct {
				ContainerPort int      `json:"container_port"`
				HealthPath    string   `json:"health_path"`
				MemoryLimitMB int64    `json:"memory_limit_mb"`
				CPUCores      float64  `json:"cpu_cores"`
				PidsLimit     int64    `json:"pids_limit"`
				Volumes       []string `json:"volumes"`
				CapAdd        []string `json:"cap_add"`
			} `json:"build"`
		} `json:"project"`
		Deployment struct {
			ID       string `json:"id"`
			ImageRef string `json:"image_ref"`
		} `json:"deployment"`
		EnvKeys          []string `json:"env_keys"`
		GeneratedSecrets []string `json:"generated_secrets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Project.ID == "" || response.Project.Slug != "uptime-demo" ||
		response.Project.SourceType != db.SourceImage ||
		response.Project.ImageRef != "louislam/uptime-kuma:1" ||
		response.Project.Route.Host != "uptime.example.com" ||
		response.Project.Build.ContainerPort != 3001 ||
		response.Project.Build.HealthPath != "/" ||
		response.Project.Build.MemoryLimitMB != 256 ||
		response.Project.Build.CPUCores != 0.5 ||
		response.Project.Build.PidsLimit != 128 ||
		len(response.Project.Build.Volumes) != 1 || response.Project.Build.Volumes[0] != "/app/data" ||
		len(response.Project.Build.CapAdd) != 3 || !containsString(response.Project.Build.CapAdd, "SETUID") {
		t.Fatalf("project response = %+v", response)
	}
	if response.Deployment.ID == "" || response.Deployment.ImageRef != "louislam/uptime-kuma:1" {
		t.Fatalf("deployment response = %+v", response.Deployment)
	}
	if len(response.EnvKeys) != 2 {
		t.Fatalf("env keys = %v", response.EnvKeys)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && deployer.count() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if deployer.count() == 0 {
		t.Fatal("template deploy did not trigger pipeline")
	}
	first := deployer.first()
	if first.ProjectID != response.Project.ID || first.DeploymentID != response.Deployment.ID {
		t.Fatalf("pipeline request = %+v", first)
	}
	envValue, err := env.manager.GetEnv(context.Background(), response.Project.ID, "UPTIME_KUMA_PORT")
	if err != nil || envValue != "3001" {
		t.Fatalf("encrypted env = %q err=%v", envValue, err)
	}
	// Concrete project data is persisted and the one-click endpoint rejects duplicates.
	rec = env.request(t, http.MethodPost, "/api/templates/uptime-kuma/deploy", map[string]any{"name": "Uptime Demo"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate template project = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTemplateDeployEndpointProvisionsAddonWithMockRuntime(t *testing.T) {
	runtime := &apiServiceRuntime{}
	var deployer *templateDeployer
	var manager *secrets.Manager
	env := newEnv(t, func(database *db.DB, secretManager *secrets.Manager, opts *api.Options) {
		manager = secretManager
		opts.Services = addons.New(database, runtime, secretManager, nil)
		deployer = &templateDeployer{db: database}
		opts.Pipeline = pipeline.New(pipeline.Options{
			DB: database, Secrets: secretManager, Deployer: deployer,
			RootCtx: context.Background(),
		})
	})
	rec := env.request(t, http.MethodPost, "/api/templates/umami/deploy", map[string]any{
		"name": "Analytics", "domain": "stats.example.com",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("deploy umami = %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
		Addons []struct {
			Engine    string `json:"engine"`
			Name      string `json:"name"`
			ServiceID string `json:"service_id"`
			Created   bool   `json:"created"`
		} `json:"addons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Project.ID == "" || len(response.Addons) != 1 ||
		response.Addons[0].Engine != db.ServicePostgres ||
		response.Addons[0].Name != "analytics-postgres" ||
		!response.Addons[0].Created || response.Addons[0].ServiceID == "" {
		t.Fatalf("response = %+v", response)
	}
	linked, err := env.db.ListProjectServices(context.Background(), response.Project.ID)
	if err != nil || len(linked) != 1 || linked[0].Engine != db.ServicePostgres {
		t.Fatalf("linked services = %+v err=%v", linked, err)
	}
	if runtime.spec.VolumeTarget != "/var/lib/postgresql" {
		t.Fatalf("mock runtime spec = %+v", runtime.spec)
	}
	secret, err := manager.GetEnv(context.Background(), response.Project.ID, "APP_SECRET")
	if err != nil || secret == "" || strings.HasPrefix(secret, "{{secret:") {
		t.Fatalf("APP_SECRET = %q err=%v", secret, err)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("response leaked generated secret: %s", rec.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && deployer.count() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if deployer.count() == 0 {
		t.Fatal("umami template deploy did not trigger pipeline")
	}
}

func TestTemplateDeployDryRunAndValidationEndpoints(t *testing.T) {
	env := newEnv(t, nil)
	rec := env.request(t, http.MethodPost, "/api/templates/umami/deploy", map[string]any{
		"name": "Preview Demo", "domain": "preview.example.com", "dry_run": true,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dry_run":true`) ||
		!strings.Contains(rec.Body.String(), `"slug":"preview-demo"`) ||
		!strings.Contains(rec.Body.String(), `"postgres"`) {
		t.Fatalf("dry run = %d %s", rec.Code, rec.Body.String())
	}
	projects, err := env.db.ListProjects(context.Background())
	if err != nil || len(projects) != 0 {
		t.Fatalf("dry run created projects: %+v err=%v", projects, err)
	}
	rec = env.request(t, http.MethodPost, "/api/templates/uptime-kuma/deploy", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing name = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/api/templates/unknown/deploy", map[string]any{"name": "Missing"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown template deploy = %d %s", rec.Code, rec.Body.String())
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
