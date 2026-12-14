package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type apiServiceRuntime struct {
	exists       bool
	volumeDelete string
	spec         docker.ServiceSpec
}

func (f *apiServiceRuntime) EnsureInternalNetwork(context.Context) (string, error) {
	return "drydock-internal", nil
}
func (f *apiServiceRuntime) EnsureVolume(context.Context, string, map[string]string) error {
	return nil
}
func (f *apiServiceRuntime) CreateService(_ context.Context, spec docker.ServiceSpec) (docker.ContainerInfo, error) {
	f.spec = spec
	f.exists = true
	return docker.ContainerInfo{ID: "svc-container", Running: true}, nil
}
func (f *apiServiceRuntime) StartContainer(context.Context, string) error {
	f.exists = true
	return nil
}
func (f *apiServiceRuntime) Inspect(context.Context, string) (docker.ContainerInfo, error) {
	if !f.exists {
		return docker.ContainerInfo{}, docker.ErrNotFound
	}
	return docker.ContainerInfo{ID: "svc-container", Running: true}, nil
}
func (f *apiServiceRuntime) InspectPort(context.Context, string, int) (docker.ContainerInfo, error) {
	return f.Inspect(context.Background(), "")
}
func (f *apiServiceRuntime) Stop(context.Context, string, time.Duration) error { return nil }
func (f *apiServiceRuntime) Remove(context.Context, string) error {
	f.exists = false
	return nil
}
func (f *apiServiceRuntime) RemoveVolume(_ context.Context, name string) error {
	f.volumeDelete = name
	return nil
}
func (f *apiServiceRuntime) Exec(context.Context, string, []string, []string, io.Reader, io.Writer, io.Writer) error {
	return nil
}
func (f *apiServiceRuntime) CopyFromContainer(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (f *apiServiceRuntime) CopyToContainer(context.Context, string, string, io.Reader) error {
	return nil
}

func TestServiceAPICRUDLinksAndRedaction(t *testing.T) {
	runtime := &apiServiceRuntime{}
	var manager *addons.Manager
	env := newEnv(t, func(d *db.DB, m *secrets.Manager, o *api.Options) {
		manager = addons.New(d, runtime, m, nil)
		o.Services = manager
	})
	project := env.createProject(t, "acme/service", "main", db.BuildModeRemote, "service.example.com")
	projectID := project["id"].(string)

	rec := env.request(t, http.MethodPost, "/api/services", map[string]any{
		"name": "primary", "engine": db.ServicePostgres, "password": "api-secret",
		"database_name": "appdb", "memory_limit_mb": 256, "cpu_cores": 0.5, "pids_limit": 64,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create service = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "api-secret") {
		t.Fatalf("service response leaked password: %s", rec.Body.String())
	}
	var created struct {
		Service map[string]any `json:"service"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	serviceID := created.Service["id"].(string)
	if created.Service["state"] != "running" || created.Service["password_configured"] != true {
		t.Fatalf("service response = %+v", created.Service)
	}
	if runtime.spec.VolumeTarget != "/var/lib/postgresql" || runtime.spec.PidsLimit != 64 {
		t.Fatalf("service spec = %+v", runtime.spec)
	}

	rec = env.request(t, http.MethodGet, "/api/services", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "api-secret") {
		t.Fatalf("list services = %d %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Services) != 1 || listed.Services[0]["name"] != "primary" {
		t.Fatalf("services = %+v", listed.Services)
	}

	rec = env.request(t, http.MethodPost, "/api/projects/"+projectID+"/services", map[string]any{"service_id": serviceID})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "next") {
		t.Fatalf("link service = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/api/projects/"+projectID+"/services", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("project services = %d", rec.Code)
	}
	var linked struct {
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &linked); err != nil {
		t.Fatal(err)
	}
	if len(linked.Services) != 1 {
		t.Fatalf("linked services = %+v", linked.Services)
	}

	rec = env.request(t, http.MethodDelete, "/api/projects/"+projectID+"/services/"+serviceID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unlink service = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodDelete, "/api/services/"+serviceID+"?delete_volume=true", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete service = %d %s", rec.Code, rec.Body.String())
	}
	if runtime.volumeDelete == "" {
		t.Fatal("delete_volume=true did not remove the volume")
	}
	if _, err := manager.Get(context.Background(), serviceID); err == nil {
		t.Fatal("service row survived delete")
	}
}
