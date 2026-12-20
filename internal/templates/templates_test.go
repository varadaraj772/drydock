package templates_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/templates"
)

func TestEmbeddedTemplatesValidate(t *testing.T) {
	list, err := templates.All()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}
	if len(list) != 5 {
		t.Fatalf("templates = %d, want 5", len(list))
	}
	expected := map[string]bool{
		"uptime-kuma": true, "pocketbase": true, "umami": true,
		"vaultwarden": true, "n8n": true,
	}
	ids := map[string]bool{}
	for _, template := range list {
		if err := templates.Validate(template); err != nil {
			t.Fatalf("%s invalid: %v", template.ID, err)
		}
		if !expected[template.ID] {
			t.Fatalf("unexpected template %q", template.ID)
		}
		if template.Image == "" || template.Port < 1 || template.Port > 65535 ||
			template.MemoryLimitMB <= 0 || template.CPUCores <= 0 || template.PidsLimit <= 0 {
			t.Fatalf("invalid limits in %+v", template)
		}
		if template.ID == "uptime-kuma" {
			if len(template.CapAdd) != 3 || !contains(template.CapAdd, "CHOWN") ||
				!contains(template.CapAdd, "SETGID") || !contains(template.CapAdd, "SETUID") {
				t.Fatalf("uptime-kuma cap_add = %v", template.CapAdd)
			}
		} else if len(template.CapAdd) != 0 {
			t.Fatalf("%s has unexpected cap_add = %v", template.ID, template.CapAdd)
		}
		if template.ID == "umami" {
			if len(template.RequiredAddons) != 1 || template.RequiredAddons[0] != "postgres" {
				t.Fatalf("umami addons = %v", template.RequiredAddons)
			}
			if len(template.EnvDefaults) == 0 || !strings.Contains(template.EnvDefaults["APP_SECRET"], "{{secret:") {
				t.Fatalf("umami env = %v", template.EnvDefaults)
			}
		}
		if ids[template.ID] {
			t.Fatalf("duplicate id %s", template.ID)
		}
		ids[template.ID] = true
	}
	if err := templates.ValidateRegistry(list); err != nil {
		t.Fatalf("registry validation: %v", err)
	}
	if err := templates.ValidateRegistry(append(list, list[0])); !errors.Is(err, templates.ErrInvalid) {
		t.Fatalf("duplicate registry error = %v", err)
	}
	if _, err := templates.Get("missing"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("missing template error = %v", err)
	}
}

func TestTemplateValidationRejectsInvalidSchema(t *testing.T) {
	base, err := templates.Get("uptime-kuma")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*templates.Template){
		"empty image":          func(tpl *templates.Template) { tpl.Image = "" },
		"zero port":            func(tpl *templates.Template) { tpl.Port = 0 },
		"large port":           func(tpl *templates.Template) { tpl.Port = 70000 },
		"zero memory":          func(tpl *templates.Template) { tpl.MemoryLimitMB = 0 },
		"negative cpu":         func(tpl *templates.Template) { tpl.CPUCores = -1 },
		"zero pids":            func(tpl *templates.Template) { tpl.PidsLimit = 0 },
		"relative volume":      func(tpl *templates.Template) { tpl.Volumes = []string{"data"} },
		"duplicate volume":     func(tpl *templates.Template) { tpl.Volumes = []string{"/data", "/data"} },
		"unknown addon":        func(tpl *templates.Template) { tpl.RequiredAddons = []string{"mysql"} },
		"duplicate addon":      func(tpl *templates.Template) { tpl.RequiredAddons = []string{"postgres", "postgres"} },
		"unsupported cap_add":  func(tpl *templates.Template) { tpl.CapAdd = []string{"SYS_ADMIN"} },
		"lowercase cap_add":    func(tpl *templates.Template) { tpl.CapAdd = []string{"setuid"} },
		"duplicate cap_add":    func(tpl *templates.Template) { tpl.CapAdd = []string{"SETUID", "SETUID"} },
		"missing env defaults": func(tpl *templates.Template) { tpl.EnvDefaults = nil },
		"invalid env key":      func(tpl *templates.Template) { tpl.EnvDefaults = map[string]string{"bad-key": "x"} },
		"bad placeholder":      func(tpl *templates.Template) { tpl.EnvDefaults = map[string]string{"SECRET": "{{secret:2}}"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			clone := *base
			clone.Volumes = append([]string{}, base.Volumes...)
			clone.RequiredAddons = append([]string{}, base.RequiredAddons...)
			clone.EnvDefaults = map[string]string{}
			for key, value := range base.EnvDefaults {
				clone.EnvDefaults[key] = value
			}
			mutate(&clone)
			if err := templates.Validate(clone); !errors.Is(err, templates.ErrInvalid) {
				t.Fatalf("Validate error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestPreviewAndRenderEnvSecrets(t *testing.T) {
	plan, err := templates.Preview("umami", templates.DeployInput{Name: "Umami Prod", Domain: "stats.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.DryRun || plan.TemplateID != "umami" || plan.Slug != "umami-prod" ||
		plan.Domain != "stats.example.com" || plan.RequiredAddons[0] != "postgres" {
		t.Fatalf("plan = %+v", plan)
	}
	if len(plan.GeneratedSecrets) != 1 || plan.GeneratedSecrets[0] != "APP_SECRET" {
		t.Fatalf("generated secrets = %v", plan.GeneratedSecrets)
	}
	if len(plan.EnvKeys) != 3 || !contains(plan.EnvKeys, "APP_SECRET") {
		t.Fatalf("env keys = %v", plan.EnvKeys)
	}
	kumaPlan, err := templates.Preview("uptime-kuma", templates.DeployInput{Name: "Monitor"})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(kumaPlan.CapAdd, "CHOWN") || !contains(kumaPlan.CapAdd, "SETUID") || !contains(kumaPlan.CapAdd, "SETGID") {
		t.Fatalf("uptime-kuma preview cap_add = %v", kumaPlan.CapAdd)
	}
	defaultDomain, err := templates.Preview("n8n", templates.DeployInput{Name: "Workflows"})
	if err != nil {
		t.Fatal(err)
	}
	if defaultDomain.Domain != "workflows.localhost" {
		t.Fatalf("default domain = %q", defaultDomain.Domain)
	}
	if _, err := templates.Preview("umami", templates.DeployInput{}); !errors.Is(err, templates.ErrInvalid) {
		t.Fatalf("empty name error = %v", err)
	}
	if _, err := templates.Preview("umami", templates.DeployInput{Name: "Bad", Domain: "https://bad.example.com"}); !errors.Is(err, templates.ErrInvalid) {
		t.Fatalf("bad domain error = %v", err)
	}

	template, err := templates.Get("vaultwarden")
	if err != nil {
		t.Fatal(err)
	}
	deterministic := bytes.Repeat([]byte{'A'}, 32)
	env, generated, err := templates.RenderEnv(*template, bytes.NewReader(deterministic))
	if err != nil {
		t.Fatal(err)
	}
	want := base64.RawURLEncoding.EncodeToString(deterministic)
	if env["ADMIN_TOKEN"] != want || env["SIGNUPS_ALLOWED"] != "false" ||
		env["WEBSOCKET_ENABLED"] != "true" {
		t.Fatalf("rendered env = %v", env)
	}
	if len(generated) != 1 || generated[0] != "ADMIN_TOKEN" {
		t.Fatalf("generated keys = %v", generated)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type recordingDeployer struct {
	calls []deployCall
}

type deployCall struct {
	projectID string
	imageRef  string
	commit    string
}

func (d *recordingDeployer) DeployImage(_ context.Context, projectID, imageRef, commit string) (*db.Deployment, error) {
	d.calls = append(d.calls, deployCall{projectID: projectID, imageRef: imageRef, commit: commit})
	return &db.Deployment{
		ID: db.NewID("dep"), ProjectID: projectID, ImageRef: imageRef,
		Status: db.DeployQueued,
	}, nil
}

type fakeServices struct {
	linked     []db.Service
	all        []db.Service
	created    []addons.CreateInput
	links      []string
	createNext int
}

func (f *fakeServices) ProjectServices(context.Context, string) ([]db.Service, error) {
	return append([]db.Service(nil), f.linked...), nil
}

func (f *fakeServices) List(context.Context) ([]db.Service, error) {
	return append([]db.Service(nil), f.all...), nil
}

func (f *fakeServices) Create(_ context.Context, input addons.CreateInput) (*db.Service, error) {
	f.created = append(f.created, input)
	f.createNext++
	service := db.Service{
		ID: "svc_created_" + input.Engine, Name: input.Name,
		Engine: input.Engine, Image: addons.DefaultImage(input.Engine),
	}
	f.all = append(f.all, service)
	return &service, nil
}

func (f *fakeServices) Link(_ context.Context, projectID, serviceID string) error {
	f.links = append(f.links, projectID+":"+serviceID)
	return nil
}

func templateTestDB(t *testing.T) (*db.DB, *secrets.Manager) {
	t.Helper()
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
	return database, secrets.New(database, cipher)
}

func TestDeployEncryptsGeneratedEnvAndTriggersPipeline(t *testing.T) {
	database, manager := templateTestDB(t)
	deployer := &recordingDeployer{}
	deterministic := bytes.Repeat([]byte{'Z'}, 32)
	service := templates.NewService(templates.Options{
		DB: database, Secrets: manager, Deployer: deployer,
		Rand: bytes.NewReader(deterministic),
	})
	result, err := service.Deploy(context.Background(), "vaultwarden", templates.DeployInput{
		Name: "Vault Demo", Domain: "vault.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.TemplateID != "vaultwarden" || result.ProjectSlug != "vault-demo" ||
		result.Domain != "vault.example.com" || len(deployer.calls) != 1 {
		t.Fatalf("result = %+v calls = %+v", result, deployer.calls)
	}
	if deployer.calls[0].projectID != result.ProjectID || deployer.calls[0].imageRef != "vaultwarden/server:latest" {
		t.Fatalf("deploy call = %+v", deployer.calls[0])
	}
	project, err := database.GetProject(context.Background(), result.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if project.SourceType != db.SourceImage || project.ImageRef != "vaultwarden/server:latest" || project.AutoDeploy {
		t.Fatalf("project = %+v", project)
	}
	route, err := database.GetRoute(context.Background(), result.ProjectID)
	if err != nil || route.Host != "vault.example.com" {
		t.Fatalf("route = %+v err=%v", route, err)
	}
	build, err := database.GetBuildConfig(context.Background(), result.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if build.MemoryLimitMB != 256 || build.CPUCores != 0.5 || build.PidsLimit != 128 ||
		build.HealthPath != "/alive" || build.ContainerPort != 80 ||
		len(build.Volumes) != 1 || build.Volumes[0] != "/data" || len(build.CapAdd) != 0 {
		t.Fatalf("build = %+v", build)
	}
	token, err := manager.GetEnv(context.Background(), result.ProjectID, "ADMIN_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	wantToken := base64.RawURLEncoding.EncodeToString(deterministic)
	if token != wantToken {
		t.Fatalf("ADMIN_TOKEN = %q, want %q", token, wantToken)
	}
	if signups, err := manager.GetEnv(context.Background(), result.ProjectID, "SIGNUPS_ALLOWED"); err != nil || signups != "false" {
		t.Fatalf("SIGNUPS_ALLOWED = %q err=%v", signups, err)
	}
	if len(result.GeneratedSecrets) != 1 || result.GeneratedSecrets[0] != "ADMIN_TOKEN" {
		t.Fatalf("generated secrets = %v", result.GeneratedSecrets)
	}
	vars, err := database.ListEnvVars(context.Background(), result.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range vars {
		if bytes.Contains(env.ValueEnc, []byte(wantToken)) {
			t.Fatalf("env %s stored plaintext secret", env.Key)
		}
	}
	if redacted := manager.Redactor().RedactString("token=" + wantToken); strings.Contains(redacted, wantToken) ||
		!strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("redactor did not mask generated secret: %q", redacted)
	}
	if _, err := service.Deploy(context.Background(), "vaultwarden", templates.DeployInput{Name: "Vault Demo"}); !errors.Is(err, templates.ErrConflict) {
		t.Fatalf("duplicate deploy error = %v", err)
	}
	if len(deployer.calls) != 1 {
		t.Fatal("duplicate deploy still triggered pipeline")
	}
}

func TestDeployUptimeKumaPersistsCapAddAndPendingMarker(t *testing.T) {
	database, manager := templateTestDB(t)
	deployer := &recordingDeployer{}
	service := templates.NewService(templates.Options{
		DB: database, Secrets: manager, Deployer: deployer,
	})
	result, err := service.Deploy(context.Background(), "uptime-kuma", templates.DeployInput{Name: "Monitor Demo"})
	if err != nil {
		t.Fatal(err)
	}
	build, err := database.GetBuildConfig(context.Background(), result.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(build.CapAdd) != 3 || !contains(build.CapAdd, "CHOWN") ||
		!contains(build.CapAdd, "SETGID") || !contains(build.CapAdd, "SETUID") {
		t.Fatalf("persisted cap_add = %v", build.CapAdd)
	}
	project, err := database.GetProject(context.Background(), result.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !project.TemplateInitialPending {
		t.Fatalf("template initial pending marker not set: %+v", project)
	}
}

func TestDeployUmamiProvisionsOrReusesPostgresAddon(t *testing.T) {
	database, manager := templateTestDB(t)
	services := &fakeServices{}
	deployer := &recordingDeployer{}
	service := templates.NewService(templates.Options{
		DB: database, Secrets: manager, Services: services, Deployer: deployer,
		Rand: bytes.NewReader(bytes.Repeat([]byte{9}, 32)),
	})
	result, err := service.Deploy(context.Background(), "umami", templates.DeployInput{
		Name: "Umami Demo", Domain: "umami.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(services.created) != 1 || services.created[0].Engine != db.ServicePostgres {
		t.Fatalf("created addons = %+v", services.created)
	}
	if len(services.links) != 1 || !strings.HasPrefix(services.links[0], result.ProjectID+":") {
		t.Fatalf("links = %v", services.links)
	}
	if len(result.Addons) != 1 || result.Addons[0].Engine != "postgres" || !result.Addons[0].Created {
		t.Fatalf("addons = %+v", result.Addons)
	}
	if _, err := manager.GetEnv(context.Background(), result.ProjectID, "APP_SECRET"); err != nil {
		t.Fatalf("APP_SECRET missing: %v", err)
	}
	if len(deployer.calls) != 1 {
		t.Fatalf("pipeline calls = %d", len(deployer.calls))
	}

	// Reuse an existing unattached Postgres service.
	database2, manager2 := templateTestDB(t)
	existing := db.Service{ID: "svc_shared", Name: "shared-pg", Engine: db.ServicePostgres, Image: addons.DefaultPostgresImage}
	services2 := &fakeServices{all: []db.Service{existing}}
	deployer2 := &recordingDeployer{}
	service2 := templates.NewService(templates.Options{
		DB: database2, Secrets: manager2, Services: services2, Deployer: deployer2,
		Rand: bytes.NewReader(bytes.Repeat([]byte{7}, 32)),
	})
	result2, err := service2.Deploy(context.Background(), "umami", templates.DeployInput{Name: "Analytics"})
	if err != nil {
		t.Fatal(err)
	}
	if len(services2.created) != 0 || len(services2.links) != 1 ||
		!strings.HasSuffix(services2.links[0], ":svc_shared") {
		t.Fatalf("reuse services created=%+v links=%v", services2.created, services2.links)
	}
	if len(result2.Addons) != 1 || !result2.Addons[0].Reused || result2.Addons[0].Name != "shared-pg" {
		t.Fatalf("reused addons = %+v", result2.Addons)
	}
}

func TestDeployRequiresDependenciesBeforeCreatingProject(t *testing.T) {
	database, manager := templateTestDB(t)
	service := templates.NewService(templates.Options{DB: database, Secrets: manager})
	if _, err := service.Deploy(context.Background(), "uptime-kuma", templates.DeployInput{Name: "Monitor"}); !errors.Is(err, templates.ErrUnavailable) {
		t.Fatalf("missing deployer error = %v", err)
	}
	if projects, _ := database.ListProjects(context.Background()); len(projects) != 0 {
		t.Fatalf("project created without pipeline: %+v", projects)
	}
	service = templates.NewService(templates.Options{
		DB: database, Secrets: manager, Deployer: &recordingDeployer{},
	})
	if _, err := service.Deploy(context.Background(), "umami", templates.DeployInput{Name: "Umami"}); !errors.Is(err, templates.ErrUnavailable) {
		t.Fatalf("missing addon manager error = %v", err)
	}
	if projects, _ := database.ListProjects(context.Background()); len(projects) != 0 {
		t.Fatalf("project created without addon manager: %+v", projects)
	}
}

type failingTemplateDeployer struct{}

func (failingTemplateDeployer) Deploy(context.Context, deploy.Request) (*db.Deployment, error) {
	return nil, errors.New("health check: connection refused")
}

type templateVolumeRemover struct {
	removed []string
}

func (r *templateVolumeRemover) RemoveVolume(_ context.Context, name string) error {
	r.removed = append(r.removed, name)
	return nil
}

type templateRouteDeleter struct {
	deleted []string
}

func (r *templateRouteDeleter) DeleteRoute(_ context.Context, projectID string) error {
	r.deleted = append(r.deleted, projectID)
	return nil
}

func TestFailedInitialTemplateDeployCleansUpProjectAndVolumes(t *testing.T) {
	database, manager := templateTestDB(t)
	remover := &templateVolumeRemover{}
	routes := &templateRouteDeleter{}
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: manager, Deployer: failingTemplateDeployer{},
		VolumeRemover: remover, RouteDeleter: routes, RootCtx: context.Background(),
	})
	service := templates.NewService(templates.Options{
		DB: database, Secrets: manager, Deployer: pipe,
	})
	result, err := service.Deploy(context.Background(), "uptime-kuma", templates.DeployInput{Name: "Failing Kuma"})
	if err != nil {
		t.Fatal(err)
	}
	pipe.Wait()
	if _, err := database.GetProject(context.Background(), result.ProjectID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("failed template project was not cleaned up: %v", err)
	}
	wantVolume, err := docker.ProjectVolumeName(result.ProjectID, "/app/data")
	if err != nil {
		t.Fatal(err)
	}
	if len(remover.removed) != 1 || remover.removed[0] != wantVolume {
		t.Fatalf("removed volumes = %v, want %s", remover.removed, wantVolume)
	}
	if len(routes.deleted) != 1 || routes.deleted[0] != result.ProjectID {
		t.Fatalf("deleted routes = %v, want %s", routes.deleted, result.ProjectID)
	}
}
