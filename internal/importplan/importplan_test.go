package importplan_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/importplan"
)

func findService(t *testing.T, plan *importplan.Plan, name string) importplan.Service {
	t.Helper()
	for _, service := range plan.Services {
		if service.Name == name {
			return service
		}
	}
	t.Fatalf("service %q not found in %+v", name, plan.Services)
	return importplan.Service{}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func containsSubstring(values []string, want string) bool {
	for _, value := range values {
		if strings.Contains(value, want) {
			return true
		}
	}
	return false
}

func TestParseComposePlan(t *testing.T) {
	data := []byte(`services:
  web:
    image: ghcr.io/example/web:1.2
    ports:
      - "8080:80"
    environment:
      NODE_ENV: production
      API_TOKEN: super-secret-token
    volumes:
      - web-data:/data
    cap_add:
      - CHOWN
      - NET_BIND_SERVICE
      - SETGID
      - CAP_SETUID
  builder:
    build:
      context: ./app
      dockerfile: Dockerfile.dev
  risky:
    image: nginx:1.27
    privileged: true
    cap_add:
      - SYS_ADMIN
      - NET_ADMIN
  broken:
    environment:
      BROKEN_SECRET: should-not-leak
`)
	plan, err := importplan.ParseCompose(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Services) != 3 {
		t.Fatalf("services = %+v", plan.Services)
	}
	web := findService(t, plan, "web")
	if web.SourceType != "image" || web.Image != "ghcr.io/example/web:1.2" || web.ContainerPort != 80 {
		t.Fatalf("web = %+v", web)
	}
	if strings.Join(web.EnvKeys, ",") != "API_TOKEN,NODE_ENV" {
		t.Fatalf("web env keys = %v", web.EnvKeys)
	}
	if len(web.Volumes) != 1 || web.Volumes[0] != "web-data:/data" {
		t.Fatalf("web volumes = %v", web.Volumes)
	}
	if strings.Join(web.CapAdd, ",") != "CHOWN,NET_BIND_SERVICE,SETGID,SETUID" {
		t.Fatalf("web cap_add = %v", web.CapAdd)
	}
	builder := findService(t, plan, "builder")
	if !builder.Build || builder.BuildContext != "./app" || builder.Dockerfile != "Dockerfile.dev" || builder.SourceType != "git" {
		t.Fatalf("builder = %+v", builder)
	}
	risky := findService(t, plan, "risky")
	if len(risky.CapAdd) != 0 {
		t.Fatalf("risky cap_add = %v", risky.CapAdd)
	}
	if !containsSubstring(plan.Warnings, "privileged") || !containsSubstring(plan.Warnings, "SYS_ADMIN") ||
		!containsSubstring(plan.Warnings, "NET_ADMIN") {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
	if !containsSubstring(plan.Errors, "broken") {
		t.Fatalf("errors = %v", plan.Errors)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"super-secret-token", "should-not-leak"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("plan leaked secret %q: %s", secret, encoded)
		}
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &shape); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"services", "errors", "warnings"} {
		if _, ok := shape[key]; !ok {
			t.Fatalf("plan JSON missing %q: %s", key, encoded)
		}
	}
	if !strings.Contains(string(shape["errors"]), "broken") || !strings.Contains(string(shape["warnings"]), "privileged") {
		t.Fatalf("errors and warnings were not separated: %s", encoded)
	}
}

func TestParseComposeMalformedInputs(t *testing.T) {
	cases := []struct {
		name string
		data string
	}{
		{"empty", ""},
		{"invalid yaml", "services:\n  - [\n"},
		{"no services", "services: {}\n"},
		{"services not mapping", "services: []\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if plan, err := importplan.ParseCompose([]byte(tc.data)); err == nil {
				t.Fatalf("ParseCompose accepted malformed input: %+v", plan)
			}
		})
	}
}

func TestParseDokkuDirectoryAndFile(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "webapp")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "VHOST"), []byte("webapp.example.com www.webapp.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "ENV"), []byte("export API_TOKEN=super-secret\nexport DATABASE_URL=postgres://secret\nBAD-KEY=hidden-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "VOLUMES"), []byte("/var/lib/dokku/data/storage/webapp:/app/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := importplan.ParseDokku(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Services) != 1 {
		t.Fatalf("services = %+v", plan.Services)
	}
	svc := plan.Services[0]
	if svc.Name != "webapp" || svc.SourceType != "git" {
		t.Fatalf("service = %+v", svc)
	}
	if !containsString(svc.Domains, "webapp.example.com") || !containsString(svc.Domains, "www.webapp.example.com") {
		t.Fatalf("domains = %v", svc.Domains)
	}
	if strings.Join(svc.EnvKeys, ",") != "API_TOKEN,DATABASE_URL" {
		t.Fatalf("env keys = %v", svc.EnvKeys)
	}
	if len(svc.Volumes) != 1 || svc.Volumes[0] != "/var/lib/dokku/data/storage/webapp:/app/data" {
		t.Fatalf("volumes = %v", svc.Volumes)
	}
	if !containsSubstring(plan.Warnings, "invalid env key") {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
	encoded, _ := json.Marshal(plan)
	for _, secret := range []string{"super-secret", "postgres://secret", "hidden-value"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("dokku plan leaked secret %q: %s", secret, encoded)
		}
	}

	filePlan, err := importplan.ParseDokku(filepath.Join(appDir, "VHOST"))
	if err != nil {
		t.Fatal(err)
	}
	if len(filePlan.Services) != 1 || filePlan.Services[0].Name != "webapp" ||
		!containsString(filePlan.Services[0].Domains, "webapp.example.com") {
		t.Fatalf("file plan = %+v", filePlan.Services)
	}
	if _, err := importplan.ParseDokku(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing dokku path accepted")
	}
}

func TestParseCoolifyJSONAndYAML(t *testing.T) {
	jsonData := []byte(`{
  "applications": [
    {
      "name": "web",
      "fqdn": "https://web.example.com/path",
      "docker_image": "ghcr.io/example/web:1.2",
      "environment": {"API_TOKEN": "coolify-secret", "NODE_ENV": "production"},
      "domains": ["www.example.com"],
      "volumes": ["/data"],
      "cap_add": ["CHOWN", "SYS_PTRACE"],
      "privileged": true
    },
    {
      "name": "worker",
      "docker_compose_raw": "services:\n  worker:\n    image: ghcr.io/example/worker:1\n    environment:\n      WORKER_SECRET: hidden-secret\n"
    }
  ],
  "databases": [{"name": "legacy-db", "engine": "mysql"}]
}`)
	yamlData := []byte(`applications:
  - name: yaml-app
    domains: yaml.example.com
    image: ghcr.io/example/yaml:2
    env:
      SECRET_TOKEN: yaml-secret
`)
	cases := []struct {
		name       string
		data       []byte
		wantApps   []string
		wantSecret []string
	}{
		{"json", jsonData, []string{"web", "worker"}, []string{"coolify-secret", "hidden-secret"}},
		{"yaml", yamlData, []string{"yaml-app"}, []string{"yaml-secret"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := importplan.ParseCoolify(tc.data)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.wantApps {
				findService(t, plan, name)
			}
			encoded, _ := json.Marshal(plan)
			for _, secret := range tc.wantSecret {
				if strings.Contains(string(encoded), secret) {
					t.Fatalf("coolify plan leaked secret %q: %s", secret, encoded)
				}
			}
			if tc.name == "json" {
				web := findService(t, plan, "web")
				if !containsString(web.Domains, "web.example.com") || !containsString(web.Domains, "www.example.com") {
					t.Fatalf("web domains = %v", web.Domains)
				}
				if strings.Join(web.EnvKeys, ",") != "API_TOKEN,NODE_ENV" {
					t.Fatalf("web env keys = %v", web.EnvKeys)
				}
				if strings.Join(web.CapAdd, ",") != "CHOWN" {
					t.Fatalf("web cap_add = %v", web.CapAdd)
				}
				if !containsSubstring(plan.Warnings, "privileged") || !containsSubstring(plan.Warnings, "SYS_PTRACE") ||
					!containsSubstring(plan.Warnings, "unsupported add-on") || !containsSubstring(plan.Warnings, "mysql") {
					t.Fatalf("json warnings = %v", plan.Warnings)
				}
				worker := findService(t, plan, "worker")
				if worker.Image != "ghcr.io/example/worker:1" || strings.Join(worker.EnvKeys, ",") != "WORKER_SECRET" {
					t.Fatalf("worker = %+v", worker)
				}
			} else {
				svc := findService(t, plan, "yaml-app")
				if !containsString(svc.Domains, "yaml.example.com") || strings.Join(svc.EnvKeys, ",") != "SECRET_TOKEN" {
					t.Fatalf("yaml service = %+v", svc)
				}
			}
		})
	}

	for name, data := range map[string]string{
		"empty":        "",
		"invalid json": `{"applications": [`,
		"invalid yaml": "applications:\n  - [\n",
	} {
		t.Run(name, func(t *testing.T) {
			if plan, err := importplan.ParseCoolify([]byte(data)); err == nil {
				t.Fatalf("ParseCoolify accepted malformed %s input: %+v", name, plan)
			}
		})
	}
	emptyPlan, err := importplan.ParseCoolify([]byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyPlan.Errors) == 0 {
		t.Fatalf("empty coolify export did not report a blocker: %+v", emptyPlan)
	}
}

func TestLoadDispatchesAndRejectsUnknownSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(path, []byte("services:\n  web:\n    image: nginx:1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := importplan.Load("compose", path)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Source != "compose" || plan.Path != path || len(plan.Services) != 1 {
		t.Fatalf("loaded plan = %+v", plan)
	}
	if _, err := importplan.Load("unknown", path); err == nil || !strings.Contains(err.Error(), "unsupported source") {
		t.Fatalf("unknown source error = %v", err)
	}
	if _, err := importplan.Load("compose", filepath.Join(dir, "missing.yml")); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestValidateApplyPreconditions(t *testing.T) {
	t.Run("valid compose", func(t *testing.T) {
		plan, err := importplan.ParseCompose([]byte(`services:
  web:
    image: nginx:1.27
  worker:
    build:
      context: ./worker
`))
		if err != nil {
			t.Fatal(err)
		}
		if err := importplan.ValidateApply(plan); err != nil {
			t.Fatalf("ValidateApply valid compose: %v", err)
		}
	})
	t.Run("blocking plan", func(t *testing.T) {
		plan, err := importplan.ParseCompose([]byte(`services:
  broken:
    environment:
      SYNTHETIC_BLOCKER: value
`))
		if err != nil {
			t.Fatal(err)
		}
		err = importplan.ValidateApply(plan)
		if err == nil || !strings.Contains(err.Error(), "blocking") || !strings.Contains(err.Error(), "broken") {
			t.Fatalf("ValidateApply blocking error = %v", err)
		}
	})
	t.Run("missing image and build context", func(t *testing.T) {
		plan, err := importplan.ParseCompose([]byte("services:\n  empty-build:\n    build: {}\n"))
		if err != nil {
			t.Fatal(err)
		}
		err = importplan.ValidateApply(plan)
		if err == nil || !strings.Contains(err.Error(), "missing both image and build context") {
			t.Fatalf("ValidateApply missing build context error = %v", err)
		}
	})
	t.Run("empty dokku directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "emptyapp")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		plan, err := importplan.ParseDokku(dir)
		if err != nil {
			t.Fatal(err)
		}
		err = importplan.ValidateApply(plan)
		if err == nil || !strings.Contains(err.Error(), "empty Dokku") {
			t.Fatalf("ValidateApply empty dokku error = %v", err)
		}
		encoded, _ := json.Marshal(plan)
		if strings.Contains(string(encoded), "dokkuMetadata") {
			t.Fatalf("internal Dokku metadata leaked into JSON: %s", encoded)
		}
	})
	t.Run("valid dokku metadata", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "app")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "VHOST"), []byte("app.example.com\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		plan, err := importplan.ParseDokku(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := importplan.ValidateApply(plan); err != nil {
			t.Fatalf("ValidateApply valid dokku: %v", err)
		}
	})
	t.Run("unsupported cap_add", func(t *testing.T) {
		plan := &importplan.Plan{
			Source: "compose",
			Services: []importplan.Service{{
				Name: "web", SourceType: "image", Image: "nginx:1.27",
				CapAdd: []string{"SYS_ADMIN"},
			}},
		}
		err := importplan.ValidateApply(plan)
		if err == nil || !strings.Contains(err.Error(), "unsupported cap_add") {
			t.Fatalf("ValidateApply cap_add error = %v", err)
		}
	})
}
