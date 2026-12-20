package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/auth"
	"github.com/varadaraj772/drydock/internal/config"
	drycrypto "github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

const (
	syntheticComposeAPIToken = "SYNTHETIC_COMPOSE_API_VALUE_91f2"
	syntheticComposeDBPass   = "SYNTHETIC_COMPOSE_DB_VALUE_82e3"
	syntheticDokkuToken      = "SYNTHETIC_DOKKU_TOKEN_VALUE_73c4"
	syntheticDokkuJWT        = "SYNTHETIC_DOKKU_JWT_VALUE_64b5"
	syntheticCoolifyToken    = "SYNTHETIC_COOLIFY_TOKEN_VALUE_55a6"
	syntheticCoolifyDBPass   = "SYNTHETIC_COOLIFY_DB_VALUE_46b7"
	syntheticBlockedValue    = "SYNTHETIC_BLOCKED_VALUE_37a8"
)

type importApplyTestEnv struct {
	cfg    config.Config
	db     *db.DB
	server *httptest.Server
	dir    string
}

func newImportApplyTestEnv(t *testing.T) *importApplyTestEnv {
	t.Helper()
	dir := t.TempDir()
	key := make([]byte, drycrypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	passwordHash, err := auth.HashPassword("test-only-password-placeholder")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateUser(ctx, "admin@example.com", "Admin", passwordHash, "admin"); err != nil {
		t.Fatal(err)
	}
	cipher, err := drycrypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	apiServer, err := api.New(api.Options{
		DB: database, Secrets: secretManager, Version: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(apiServer.Handler())
	t.Cleanup(server.Close)
	t.Cleanup(func() { _ = database.Close() })
	return &importApplyTestEnv{
		cfg: config.Config{
			DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath,
		},
		db: database, server: server, dir: dir,
	}
}

func captureImportOutput(t *testing.T, fn func() error) (string, string, error) {
	t.Helper()
	outFile, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	errFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outFile, errFile
	runErr := fn()
	os.Stdout, os.Stderr = oldOut, oldErr
	_ = outFile.Close()
	_ = errFile.Close()
	outBytes, readErr := os.ReadFile(outFile.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	errBytes, readErr := os.ReadFile(errFile.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(outBytes), string(errBytes), runErr
}

func requireNoSyntheticLeak(t *testing.T, values map[string]string, outputs ...string) {
	t.Helper()
	combined := strings.Join(outputs, "\n")
	for name, value := range values {
		if strings.Contains(combined, value) {
			t.Fatalf("apply output leaked synthetic %s", name)
		}
	}
}

func countSessions(t *testing.T, database *db.DB) int {
	t.Helper()
	var count int
	if err := database.Reader().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func projectCount(t *testing.T, database *db.DB) int {
	t.Helper()
	projects, err := database.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(projects)
}

func decodeApplySummary(t *testing.T, out string) importApplySummary {
	t.Helper()
	var summary importApplySummary
	if err := json.Unmarshal([]byte(out), &summary); err != nil {
		t.Fatalf("apply output is not valid summary JSON: %v", err)
	}
	return summary
}

func TestImportApplyValidSourcesCreateProjects(t *testing.T) {
	t.Run("compose", func(t *testing.T) {
		env := newImportApplyTestEnv(t)
		path := filepath.Join(env.dir, "compose.yml")
		if err := os.WriteFile(path, []byte(`services:
  web:
    image: ghcr.io/example/web:1.4
    ports:
      - "8080:80"
    environment:
      API_TOKEN: `+syntheticComposeAPIToken+`
      DB_PASSWORD: `+syntheticComposeDBPass+`
    volumes:
      - web-data:/data
      - ./config:/etc/web
    cap_add:
      - NET_BIND_SERVICE
      - SYS_ADMIN
    deploy:
      resources:
        limits:
          memory: 256M
          cpus: "0.5"
  worker:
    build:
      context: ./worker
      dockerfile: Dockerfile.worker
`), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut, err := captureImportOutput(t, func() error {
			return importCmd(env.cfg, []string{
				"--from", "compose", path, "--apply", "--json", "--daemon-url", env.server.URL,
			})
		})
		if err != nil {
			t.Fatalf("compose apply failed: %v", err)
		}
		requireNoSyntheticLeak(t, map[string]string{
			"Compose API token":   syntheticComposeAPIToken,
			"Compose DB password": syntheticComposeDBPass,
		}, out, errOut)
		summary := decodeApplySummary(t, out)
		if summary.Source != "compose" || summary.Server != "local" || summary.ServerID != "local" ||
			len(summary.Projects) != 2 || len(summary.Errors) != 0 || len(summary.Skipped) != 0 {
			t.Fatalf("unexpected compose summary: %+v", summary)
		}
		if !hasSubstring(summary.Warnings, "SYS_ADMIN") {
			t.Fatalf("summary warnings = %v, want dropped SYS_ADMIN warning", summary.Warnings)
		}
		web := findAppliedProject(t, summary.Projects, "web")
		if web.Host != "web.localhost" || web.SourceType != db.SourceImage ||
			web.ImageRef != "ghcr.io/example/web:1.4" || web.ContainerPort != 80 ||
			strings.Join(web.CapAdd, ",") != "NET_BIND_SERVICE" ||
			strings.Join(web.Volumes, ",") != "/data,/etc/web" ||
			strings.Join(web.EnvKeys, ",") != "API_TOKEN,DB_PASSWORD" {
			t.Fatalf("web summary = %+v", web)
		}
		worker := findAppliedProject(t, summary.Projects, "worker")
		if worker.Host != "worker.localhost" || worker.SourceType != db.SourceGit ||
			worker.ImageRef != "" || worker.BuildMode != db.BuildModeLocal || worker.DockerfilePath != "Dockerfile.worker" {
			t.Fatalf("worker summary = %+v", worker)
		}

		ctx := context.Background()
		webProject, err := env.db.GetProjectBySlug(ctx, "web")
		if err != nil {
			t.Fatal(err)
		}
		if webProject.ID != web.ID || webProject.SourceType != db.SourceImage || webProject.ImageRef != "ghcr.io/example/web:1.4" ||
			webProject.ServerID != db.ServerModeLocal {
			t.Fatalf("web project = %+v", webProject)
		}
		webBuild, err := env.db.GetBuildConfig(ctx, webProject.ID)
		if err != nil {
			t.Fatal(err)
		}
		if webBuild.ContainerPort != 80 || webBuild.MemoryLimitMB != 256 || webBuild.CPUCores != 0.5 ||
			strings.Join(webBuild.CapAdd, ",") != "NET_BIND_SERVICE" ||
			strings.Join(webBuild.Volumes, ",") != "/data,/etc/web" {
			t.Fatalf("web build = %+v", webBuild)
		}
		webRoute, err := env.db.GetRoute(ctx, webProject.ID)
		if err != nil || webRoute.Host != "web.localhost" {
			t.Fatalf("web route = %+v err=%v", webRoute, err)
		}
		workerProject, err := env.db.GetProjectBySlug(ctx, "worker")
		if err != nil {
			t.Fatal(err)
		}
		workerBuild, err := env.db.GetBuildConfig(ctx, workerProject.ID)
		if err != nil {
			t.Fatal(err)
		}
		if workerProject.SourceType != db.SourceGit || workerBuild.BuildMode != db.BuildModeLocal ||
			workerBuild.DockerfilePath != "Dockerfile.worker" || len(workerBuild.CapAdd) != 0 {
			t.Fatalf("worker project/build = %+v / %+v", workerProject, workerBuild)
		}
		if got := projectCount(t, env.db); got != 2 {
			t.Fatalf("projects = %d, want 2", got)
		}
		if got := countSessions(t, env.db); got != 0 {
			t.Fatalf("ephemeral sessions left after success: %d", got)
		}
	})

	t.Run("dokku", func(t *testing.T) {
		env := newImportApplyTestEnv(t)
		appDir := filepath.Join(env.dir, "dokku", "app")
		if err := os.MkdirAll(appDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "VHOST"), []byte("app.example.com www.app.example.com\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "ENV"), []byte("export API_TOKEN="+syntheticDokkuToken+"\nexport JWT_SECRET="+syntheticDokkuJWT+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "VOLUMES"), []byte("/var/lib/dokku/data/storage/app:/app/data\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut, err := captureImportOutput(t, func() error {
			return importCmd(env.cfg, []string{
				"--from", "dokku", filepath.Join(env.dir, "dokku"), "--apply", "--json", "--daemon-url", env.server.URL,
			})
		})
		if err != nil {
			t.Fatalf("dokku apply failed: %v", err)
		}
		requireNoSyntheticLeak(t, map[string]string{
			"Dokku API token": syntheticDokkuToken,
			"Dokku JWT":       syntheticDokkuJWT,
		}, out, errOut)
		summary := decodeApplySummary(t, out)
		if summary.Source != "dokku" || len(summary.Projects) != 1 || len(summary.Errors) != 0 {
			t.Fatalf("unexpected dokku summary: %+v", summary)
		}
		applied := summary.Projects[0]
		if applied.Slug != "app" || applied.Host != "app.example.com" || applied.SourceType != db.SourceGit ||
			applied.BuildMode != db.BuildModeLocal || strings.Join(applied.Volumes, ",") != "/app/data" ||
			strings.Join(applied.EnvKeys, ",") != "API_TOKEN,JWT_SECRET" {
			t.Fatalf("dokku project summary = %+v", applied)
		}
		ctx := context.Background()
		project, err := env.db.GetProjectBySlug(ctx, "app")
		if err != nil {
			t.Fatal(err)
		}
		build, err := env.db.GetBuildConfig(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		route, err := env.db.GetRoute(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		if project.SourceType != db.SourceGit || build.BuildMode != db.BuildModeLocal ||
			strings.Join(build.Volumes, ",") != "/app/data" || route.Host != "app.example.com" {
			t.Fatalf("dokku project=%+v build=%+v route=%+v", project, build, route)
		}
		if got := countSessions(t, env.db); got != 0 {
			t.Fatalf("ephemeral sessions left after dokku apply: %d", got)
		}
	})

	t.Run("coolify", func(t *testing.T) {
		env := newImportApplyTestEnv(t)
		path := filepath.Join(env.dir, "coolify.json")
		data := `{"applications":[{"name":"cool-web","fqdn":"cool.example.com,www.cool.example.com","docker_image":"ghcr.io/example/cool:2","environment":{"API_TOKEN":"` +
			syntheticCoolifyToken + `","DB_PASSWORD":"` + syntheticCoolifyDBPass + `"},"volumes":["/data"],"cap_add":["CHOWN","SYS_ADMIN"],"privileged":true}],"databases":[{"name":"legacy","engine":"mysql"}]}`
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut, err := captureImportOutput(t, func() error {
			return importCmd(env.cfg, []string{
				"--from", "coolify", path, "--apply", "--json", "--daemon-url", env.server.URL,
			})
		})
		if err != nil {
			t.Fatalf("coolify apply failed: %v", err)
		}
		requireNoSyntheticLeak(t, map[string]string{
			"Coolify API token":   syntheticCoolifyToken,
			"Coolify DB password": syntheticCoolifyDBPass,
		}, out, errOut)
		summary := decodeApplySummary(t, out)
		if summary.Source != "coolify" || len(summary.Projects) != 1 || len(summary.Errors) != 0 {
			t.Fatalf("unexpected coolify summary: %+v", summary)
		}
		cool := summary.Projects[0]
		if cool.Slug != "cool-web" || cool.Host != "cool.example.com" || cool.SourceType != db.SourceImage ||
			cool.ImageRef != "ghcr.io/example/cool:2" || strings.Join(cool.CapAdd, ",") != "CHOWN" ||
			strings.Join(cool.Volumes, ",") != "/data" || strings.Join(cool.EnvKeys, ",") != "API_TOKEN,DB_PASSWORD" {
			t.Fatalf("coolify project summary = %+v", cool)
		}
		if !hasSubstring(summary.Warnings, "SYS_ADMIN") || !hasSubstring(summary.Warnings, "unsupported add-on") ||
			!hasSubstring(summary.Warnings, "privileged") {
			t.Fatalf("coolify warnings = %v", summary.Warnings)
		}
		ctx := context.Background()
		project, err := env.db.GetProjectBySlug(ctx, "cool-web")
		if err != nil {
			t.Fatal(err)
		}
		build, err := env.db.GetBuildConfig(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(build.CapAdd, ",") != "CHOWN" || strings.Join(build.Volumes, ",") != "/data" {
			t.Fatalf("coolify build = %+v", build)
		}
		if got := countSessions(t, env.db); got != 0 {
			t.Fatalf("ephemeral sessions left after coolify apply: %d", got)
		}
	})
}

func findAppliedProject(t *testing.T, projects []importApplyProject, slug string) importApplyProject {
	t.Helper()
	for _, project := range projects {
		if project.Slug == slug {
			return project
		}
	}
	t.Fatalf("project slug %q not found in %+v", slug, projects)
	return importApplyProject{}
}

func TestImportApplyHumanSummary(t *testing.T) {
	env := newImportApplyTestEnv(t)
	path := filepath.Join(env.dir, "compose.yml")
	if err := os.WriteFile(path, []byte(`services:
  web:
    image: nginx:1.27
    environment:
      API_TOKEN: `+syntheticComposeAPIToken+`
    cap_add:
      - NET_BIND_SERVICE
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{
			"--from", "compose", path, "--apply", "--daemon-url", env.server.URL,
		})
	})
	if err != nil {
		t.Fatalf("human apply failed: %v", err)
	}
	requireNoSyntheticLeak(t, map[string]string{"Compose API token": syntheticComposeAPIToken}, out, errOut)
	for _, expected := range []string{
		"compose import apply", "server local", "server_id: local",
		"created 1 project(s)", "project web (web)", "host: web.localhost",
		"cap_add: NET_BIND_SERVICE", "env keys: API_TOKEN",
	} {
		if !strings.Contains(out, expected) {
			t.Fatalf("human apply output missing %q:\n%s", expected, out)
		}
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("ephemeral sessions left after human apply: %d", got)
	}
}

func TestImportApplyPreconditionsRejectWithoutMutation(t *testing.T) {
	cases := []struct {
		name      string
		fixture   func(t *testing.T, env *importApplyTestEnv) []string
		wantError string
		forbidden map[string]string
	}{
		{
			name: "blocking plan",
			fixture: func(t *testing.T, env *importApplyTestEnv) []string {
				path := filepath.Join(env.dir, "blocking.yml")
				if err := os.WriteFile(path, []byte(`services:
  good:
    image: nginx:1.27
  broken:
    environment:
      API_TOKEN: `+syntheticBlockedValue+`
`), 0o600); err != nil {
					t.Fatal(err)
				}
				return []string{"--from", "compose", path, "--apply", "--json"}
			},
			wantError: "blocking error",
			forbidden: map[string]string{"blocked token": syntheticBlockedValue},
		},
		{
			name: "empty dokku directory",
			fixture: func(t *testing.T, env *importApplyTestEnv) []string {
				dir := filepath.Join(env.dir, "empty-dokku")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				return []string{"--from", "dokku", dir, "--apply", "--json"}
			},
			wantError: "empty Dokku",
		},
		{
			name: "missing image and build context",
			fixture: func(t *testing.T, env *importApplyTestEnv) []string {
				path := filepath.Join(env.dir, "missing-build.yml")
				if err := os.WriteFile(path, []byte("services:\n  empty:\n    build: {}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return []string{"--from", "compose", path, "--apply", "--json"}
			},
			wantError: "missing both image and build context",
		},
		{
			name: "duplicate slug in plan",
			fixture: func(t *testing.T, env *importApplyTestEnv) []string {
				path := filepath.Join(env.dir, "duplicate.yml")
				if err := os.WriteFile(path, []byte(`services:
  "Web App":
    image: nginx:1.27
  web-app:
    image: busybox:1.36
`), 0o600); err != nil {
					t.Fatal(err)
				}
				return []string{"--from", "compose", path, "--apply", "--json"}
			},
			wantError: "duplicate project slug",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newImportApplyTestEnv(t)
			args := tc.fixture(t, env)
			args = append(args, "--daemon-url", env.server.URL)
			out, errOut, err := captureImportOutput(t, func() error {
				return importCmd(env.cfg, args)
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("apply error = %v, want %q", err, tc.wantError)
			}
			if tc.forbidden != nil {
				requireNoSyntheticLeak(t, tc.forbidden, out, errOut, err.Error())
			}
			summary := decodeApplySummary(t, out)
			if len(summary.Errors) == 0 || len(summary.Projects) != 0 {
				t.Fatalf("rejected apply summary = %+v", summary)
			}
			if got := projectCount(t, env.db); got != 0 {
				t.Fatalf("rejected apply created %d project(s)", got)
			}
			if got := countSessions(t, env.db); got != 0 {
				t.Fatalf("rejected apply left %d session(s)", got)
			}
		})
	}
}

func TestImportApplyExistingSlugRequiresSkip(t *testing.T) {
	env := newImportApplyTestEnv(t)
	ctx := context.Background()
	existing, err := env.db.CreateProject(ctx, "Existing Web", "web-app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	existingBefore, err := env.db.GetProject(ctx, existing.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(env.dir, "compose.yml")
	if err := os.WriteFile(path, []byte(`services:
  web-app:
    image: nginx:1.27
    environment:
      API_TOKEN: `+syntheticComposeAPIToken+`
  fresh-app:
    image: busybox:1.36
    environment:
      DB_PASSWORD: `+syntheticComposeDBPass+`
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, applyErr := captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{
			"--from", "compose", path, "--apply", "--json", "--daemon-url", env.server.URL,
		})
	})
	if applyErr == nil || !strings.Contains(applyErr.Error(), "already exists") {
		t.Fatalf("existing slug apply error = %v", applyErr)
	}
	requireNoSyntheticLeak(t, map[string]string{
		"Compose API token":   syntheticComposeAPIToken,
		"Compose DB password": syntheticComposeDBPass,
	}, out, errOut, applyErr.Error())
	if got := projectCount(t, env.db); got != 1 {
		t.Fatalf("rejected existing slug changed project count to %d", got)
	}
	existingAfter, err := env.db.GetProject(ctx, existing.ID)
	if err != nil {
		t.Fatal(err)
	}
	if existingAfter.Name != existingBefore.Name || !existingAfter.UpdatedAt.Equal(existingBefore.UpdatedAt) {
		t.Fatalf("existing project was mutated: before=%+v after=%+v", existingBefore, existingAfter)
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("existing slug rejection left %d session(s)", got)
	}

	out, errOut, err = captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{
			"--from", "compose", path, "--apply", "--skip-existing", "--json", "--daemon-url", env.server.URL,
		})
	})
	if err != nil {
		t.Fatalf("skip-existing apply failed: %v", err)
	}
	requireNoSyntheticLeak(t, map[string]string{
		"Compose API token":   syntheticComposeAPIToken,
		"Compose DB password": syntheticComposeDBPass,
	}, out, errOut)
	summary := decodeApplySummary(t, out)
	if len(summary.Errors) != 0 || len(summary.Skipped) != 1 || summary.Skipped[0] != "web-app" ||
		len(summary.Projects) != 1 || summary.Projects[0].Slug != "fresh-app" {
		t.Fatalf("skip-existing summary = %+v", summary)
	}
	if got := projectCount(t, env.db); got != 2 {
		t.Fatalf("skip-existing project count = %d, want 2", got)
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("skip-existing left %d session(s)", got)
	}
}

func TestImportApplyExplicitServerSelection(t *testing.T) {
	env := newImportApplyTestEnv(t)
	ctx := context.Background()
	target := &db.Server{ID: db.NewID("srv"), Name: "edge-worker", Mode: db.ServerModeAgent, Status: db.ServerStatusOffline}
	if err := env.db.CreateServer(ctx, target); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(env.dir, "compose.yml")
	if err := os.WriteFile(path, []byte("services:\n  edge-app:\n    image: nginx:1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{
			"--from", "compose", path, "--apply", "--json", "--server", "edge-worker", "--daemon-url", env.server.URL,
		})
	})
	if err != nil {
		t.Fatalf("explicit server apply failed: %v\n%s\n%s", err, out, errOut)
	}
	summary := decodeApplySummary(t, out)
	if summary.Server != "edge-worker" || summary.ServerID != target.ID ||
		len(summary.Projects) != 1 || summary.Projects[0].ServerID != target.ID {
		t.Fatalf("explicit server summary = %+v", summary)
	}
	project, err := env.db.GetProjectBySlug(ctx, "edge-app")
	if err != nil {
		t.Fatal(err)
	}
	if project.ServerID != target.ID {
		t.Fatalf("project server_id = %q, want %q", project.ServerID, target.ID)
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("explicit server apply left %d session(s)", got)
	}
}

func TestImportApplyRollsBackPartialCreatesAndCleansSession(t *testing.T) {
	env := newImportApplyTestEnv(t)
	var mu sync.Mutex
	postCount := 0
	deleteCount := 0
	cookieCount := 0
	var deletedIDs []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if cookie, err := r.Cookie(auth.CookieName); err == nil && cookie.Value != "" {
			mu.Lock()
			cookieCount++
			mu.Unlock()
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/projects":
			var req struct {
				Name          string   `json:"name"`
				Slug          string   `json:"slug"`
				Host          string   `json:"host"`
				ServerID      string   `json:"server_id"`
				SourceType    string   `json:"source_type"`
				ImageRef      string   `json:"image_ref"`
				BuildMode     string   `json:"build_mode"`
				ContainerPort int      `json:"container_port"`
				CapAdd        []string `json:"cap_add"`
				Volumes       []string `json:"volumes"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
				return
			}
			mu.Lock()
			postCount++
			current := postCount
			mu.Unlock()
			if current == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":"simulated create failure"}`)
				return
			}
			project, err := env.db.CreateProject(r.Context(), req.Name, req.Slug, "", "main", "")
			if err != nil {
				http.Error(w, `{"error":"fake create failed"}`, http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project": map[string]any{
					"id": project.ID, "name": project.Name, "slug": project.Slug,
					"server_id": req.ServerID, "source_type": req.SourceType, "image_ref": req.ImageRef,
					"build": map[string]any{
						"mode": req.BuildMode, "container_port": req.ContainerPort,
						"cap_add": req.CapAdd, "volumes": req.Volumes,
					},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/projects/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/projects/")
			mu.Lock()
			deleteCount++
			deletedIDs = append(deletedIDs, id)
			mu.Unlock()
			if err := env.db.DeleteProject(r.Context(), id); err != nil {
				http.Error(w, `{"error":"fake delete failed"}`, http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	defer fake.Close()

	path := filepath.Join(env.dir, "compose.yml")
	if err := os.WriteFile(path, []byte(`services:
  alpha:
    image: nginx:1.27
    environment:
      API_TOKEN: `+syntheticComposeAPIToken+`
  beta:
    image: busybox:1.36
    environment:
      DB_PASSWORD: `+syntheticComposeDBPass+`
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{
			"--from", "compose", path, "--apply", "--json", "--daemon-url", fake.URL,
		})
	})
	if err == nil || !strings.Contains(err.Error(), "simulated create failure") {
		t.Fatalf("partial failure error = %v", err)
	}
	requireNoSyntheticLeak(t, map[string]string{
		"Compose API token":   syntheticComposeAPIToken,
		"Compose DB password": syntheticComposeDBPass,
	}, out, errOut, err.Error())
	summary := decodeApplySummary(t, out)
	if len(summary.Errors) == 0 || len(summary.Projects) != 0 {
		t.Fatalf("rollback summary = %+v, want errors and no retained projects", summary)
	}
	if got := projectCount(t, env.db); got != 0 {
		t.Fatalf("partial apply left %d orphan project(s)", got)
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("partial apply left %d session(s)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if postCount != 2 || deleteCount != 1 || len(deletedIDs) != 1 || deletedIDs[0] == "" || cookieCount < 3 {
		t.Fatalf("fake API calls: posts=%d deletes=%d deleted=%v cookies=%d", postCount, deleteCount, deletedIDs, cookieCount)
	}
}

func TestImportApplyUnreachableDaemonCleansSession(t *testing.T) {
	env := newImportApplyTestEnv(t)
	path := filepath.Join(env.dir, "compose.yml")
	if err := os.WriteFile(path, []byte(`services:
  web:
    image: nginx:1.27
    environment:
      API_TOKEN: `+syntheticComposeAPIToken+`
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{
			"--from", "compose", path, "--apply", "--json", "--daemon-url", "http://localhost:1",
		})
	})
	if err == nil {
		t.Fatal("apply against unreachable daemon succeeded")
	}
	requireNoSyntheticLeak(t, map[string]string{"Compose API token": syntheticComposeAPIToken}, out, errOut, err.Error())
	summary := decodeApplySummary(t, out)
	if len(summary.Errors) == 0 || len(summary.Projects) != 0 {
		t.Fatalf("unreachable daemon summary = %+v", summary)
	}
	if got := projectCount(t, env.db); got != 0 {
		t.Fatalf("unreachable apply created %d project(s)", got)
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("unreachable apply left %d session(s)", got)
	}
}

func TestImportApplyUsesDaemonURLFromEnvironment(t *testing.T) {
	env := newImportApplyTestEnv(t)
	t.Setenv("DRYDOCK_DAEMON_URL", env.server.URL)
	path := filepath.Join(env.dir, "compose.yml")
	if err := os.WriteFile(path, []byte("services:\n  env-app:\n    image: nginx:1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := captureImportOutput(t, func() error {
		return importCmd(env.cfg, []string{"--from", "compose", path, "--apply", "--json"})
	})
	if err != nil {
		t.Fatalf("apply with DRYDOCK_DAEMON_URL failed: %v\n%s", err, errOut)
	}
	summary := decodeApplySummary(t, out)
	if len(summary.Projects) != 1 || summary.Projects[0].Slug != "env-app" || summary.Server != "local" {
		t.Fatalf("env daemon URL summary = %+v", summary)
	}
	if got := countSessions(t, env.db); got != 0 {
		t.Fatalf("env daemon URL apply left %d session(s)", got)
	}
}
