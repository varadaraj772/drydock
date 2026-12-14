package compose_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/compose"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type fakeRuntime struct{}

func (fakeRuntime) EnsureInternalNetwork(context.Context) (string, error) {
	return "drydock-internal", nil
}
func (fakeRuntime) EnsureVolume(context.Context, string, map[string]string) error {
	return nil
}
func (fakeRuntime) CreateService(context.Context, docker.ServiceSpec) (docker.ContainerInfo, error) {
	return docker.ContainerInfo{ID: "container", Running: true}, nil
}
func (fakeRuntime) StartContainer(context.Context, string) error { return nil }
func (fakeRuntime) Inspect(context.Context, string) (docker.ContainerInfo, error) {
	return docker.ContainerInfo{}, docker.ErrNotFound
}
func (fakeRuntime) InspectPort(context.Context, string, int) (docker.ContainerInfo, error) {
	return docker.ContainerInfo{}, docker.ErrNotFound
}
func (fakeRuntime) Stop(context.Context, string, time.Duration) error { return nil }
func (fakeRuntime) Remove(context.Context, string) error              { return nil }
func (fakeRuntime) RemoveVolume(context.Context, string) error        { return nil }
func (fakeRuntime) Exec(context.Context, string, []string, []string, io.Reader, io.Writer, io.Writer) error {
	return nil
}
func (fakeRuntime) CopyFromContainer(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}
func (fakeRuntime) CopyToContainer(context.Context, string, string, io.Reader) error { return nil }

const sample = `
services:
  web:
    image: ghcr.io/example/web:1.2
    ports:
      - "8080:80"
      - "127.0.0.1:9000:9000/udp"
    environment:
      NODE_ENV: production
      API_TOKEN: super-secret-token
    volumes:
      - web-data:/data
    deploy:
      resources:
        limits:
          memory: 256M
          cpus: "0.5"
  builder:
    build:
      context: ./app
      dockerfile: Dockerfile.dev
    ports:
      - "3000"
  db:
    image: postgres:18-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: database-secret
  cache:
    image: valkey/valkey:8
  nosql:
    image: mongo:8
`

func TestParsePreview(t *testing.T) {
	plan, err := compose.Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Preview.Services) != 2 {
		t.Fatalf("apps = %d, want 2", len(plan.Preview.Services))
	}
	if len(plan.Preview.Addons) != 3 {
		t.Fatalf("addons = %d, want 3", len(plan.Preview.Addons))
	}
	var web compose.App
	for _, app := range plan.Preview.Services {
		if app.Name == "web" {
			web = app
		}
	}
	if web.Name != "web" {
		t.Fatalf("web app missing: %+v", plan.Preview.Services)
	}
	if web.SourceType != db.SourceImage || web.Image != "ghcr.io/example/web:1.2" {
		t.Fatalf("unexpected web preview: %+v", web)
	}
	if web.ContainerPort != 80 {
		t.Fatalf("container port = %d, want 80", web.ContainerPort)
	}
	if web.MemoryMB != 256 {
		t.Fatalf("memory = %d MB, want 256", web.MemoryMB)
	}
	if web.CPUs != 0.5 {
		t.Fatalf("cpus = %v, want 0.5", web.CPUs)
	}
	if len(web.Environment) != 2 {
		t.Fatalf("env keys = %+v", web.Environment)
	}
	data, err := json.Marshal(plan.Preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "super-secret-token") || strings.Contains(string(data), "database-secret") {
		t.Fatalf("preview leaked environment values: %s", data)
	}
	engines := map[string]bool{}
	for _, addon := range plan.Preview.Addons {
		engines[addon.Engine] = true
	}
	for _, engine := range []string{db.ServicePostgres, db.ServiceRedis, db.ServiceMongoDB} {
		if !engines[engine] {
			t.Fatalf("missing add-on engine %s in %+v", engine, plan.Preview.Addons)
		}
	}
}

func TestApplyCreatesProjectAndEnv(t *testing.T) {
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	plan, err := compose.Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	importer := compose.Importer{DB: database, Secrets: secretManager}
	result, err := importer.Apply(context.Background(), plan, "apps.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Projects) != 2 {
		t.Fatalf("projects = %+v", result.Projects)
	}
	project, err := database.GetProjectBySlug(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if project.SourceType != db.SourceImage || project.ImageRef != "ghcr.io/example/web:1.2" {
		t.Fatalf("unexpected project: %+v", project)
	}
	build, err := database.GetBuildConfig(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if build.ContainerPort != 80 || build.MemoryBytes != 256<<20 {
		t.Fatalf("unexpected build config: %+v", build)
	}
	route, err := database.GetRoute(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if route.Host != "web.apps.example.com" {
		t.Fatalf("route host = %q", route.Host)
	}
	value, err := secretManager.GetEnv(context.Background(), project.ID, "API_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	if value != "super-secret-token" {
		t.Fatalf("env value = %q", value)
	}
	if len(result.Warnings) == 0 {
		t.Fatal("expected a warning about skipped database services")
	}
}

func TestApplyCreatesDatabaseAddon(t *testing.T) {
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	plan, err := compose.Parse([]byte(`
services:
  db:
    image: postgres:18-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: database-secret
      POSTGRES_DB: appdb
`))
	if err != nil {
		t.Fatal(err)
	}
	importer := compose.Importer{
		DB: database, Secrets: secretManager,
		Services: addons.New(database, fakeRuntime{}, secretManager, nil),
	}
	result, err := importer.Apply(context.Background(), plan, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Services) != 1 {
		t.Fatalf("services = %+v", result.Services)
	}
	service, err := database.GetServiceByName(context.Background(), "db")
	if err != nil {
		t.Fatal(err)
	}
	if service.Engine != db.ServicePostgres || service.Username != "app" || service.DatabaseName != "appdb" {
		t.Fatalf("unexpected service: %+v", service)
	}
	password, err := secretManager.OpenInstance(
		secrets.ServicePasswordSecretName(service.ID), secrets.ServicePasswordKind, service.PasswordEnc,
	)
	if err != nil {
		t.Fatal(err)
	}
	if string(password) != "database-secret" {
		t.Fatalf("password = %q", password)
	}
}

func TestParseRejectsEmpty(t *testing.T) {
	if _, err := compose.Parse([]byte("")); err == nil {
		t.Fatal("empty compose document was accepted")
	}
	if _, err := compose.Parse([]byte("services: {}\n")); err == nil {
		t.Fatal("compose document without services was accepted")
	}
}
