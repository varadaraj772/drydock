package api_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/auth"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/github"
	"github.com/varadaraj772/drydock/internal/logstream"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type testEnv struct {
	db      *db.DB
	manager *secrets.Manager
	server  *api.Server
	handler http.Handler
	cookie  *http.Cookie
	user    *db.User
}

func newEnv(t *testing.T, mutate func(*db.DB, *secrets.Manager, *api.Options)) *testEnv {
	t.Helper()
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	key := bytes.Repeat([]byte{7}, crypto.KeySize)
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	manager := secrets.New(d, cipher)
	opts := api.Options{DB: d, Secrets: manager, Version: "test"}
	if mutate != nil {
		mutate(d, manager, &opts)
	}
	server, err := api.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	token := server.SetupToken()
	if token == "" {
		t.Fatal("setup token was not generated")
	}
	body, _ := json.Marshal(map[string]any{
		"token": token, "email": "admin@example.com", "name": "Admin", "password": "password123",
	})
	setupReq := httptest.NewRequest(http.MethodPost, "/api/setup", bytes.NewReader(body))
	setupReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, setupReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup status = %d body = %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("setup did not issue a session cookie")
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie flags = %+v", cookie)
	}
	user, err := d.GetUserByEmail(context.Background(), "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{db: d, manager: manager, server: server, handler: server.Handler(), cookie: cookie, user: user}
}

func (e *testEnv) request(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if e.cookie != nil {
		req.AddCookie(e.cookie)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) loginCookie(t *testing.T, email, password string) *http.Cookie {
	t.Helper()
	rec := e.requestNoCookie(t, http.MethodPost, "/api/auth/login", map[string]string{"email": email, "password": password})
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login cookie missing")
	}
	return cookies[0]
}

func (e *testEnv) requestNoCookie(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) createProject(t *testing.T, fullName, branch, mode, host string) map[string]any {
	t.Helper()
	rec := e.request(t, http.MethodPost, "/api/projects", map[string]any{
		"name": "Demo " + db.NewID(""), "repo_full_name": fullName, "branch": branch,
		"host": host, "build_mode": mode, "health_path": "/", "container_port": 3000,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Project map[string]any `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Project
}

func TestSetupLocksAndLogin(t *testing.T) {
	env := newEnv(t, nil)
	if rec := env.requestNoCookie(t, http.MethodPost, "/api/setup", map[string]any{
		"token": "wrong", "email": "x@example.com", "name": "X", "password": "password123",
	}); rec.Code != http.StatusConflict {
		t.Fatalf("second setup = %d", rec.Code)
	}
	if rec := env.requestNoCookie(t, http.MethodPost, "/api/auth/login", map[string]string{
		"email": "admin@example.com", "password": "wrong",
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login = %d", rec.Code)
	}
	cookie := env.loginCookie(t, "admin@example.com", "password123")
	if cookie.HttpOnly != true {
		t.Fatal("login cookie not HttpOnly")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("me = %d", rec.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	env := newEnv(t, nil)
	for i := 0; i < 5; i++ {
		rec := env.requestNoCookie(t, http.MethodPost, "/api/auth/login", map[string]string{
			"email": "admin@example.com", "password": "bad",
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, rec.Code)
		}
	}
	rec := env.requestNoCookie(t, http.MethodPost, "/api/auth/login", map[string]string{
		"email": "admin@example.com", "password": "password123",
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate limit status = %d", rec.Code)
	}
}

func TestAuthAndProjectRBAC(t *testing.T) {
	env := newEnv(t, nil)
	project := env.createProject(t, "acme/demo", "main", db.BuildModeRemote, "demo.example.com")
	projectID := project["id"].(string)

	hash, _ := auth.HashPassword("password123")
	member, err := env.db.CreateUser(context.Background(), "member@example.com", "Member", hash, "member")
	if err != nil {
		t.Fatal(err)
	}
	memberCookie := env.loginCookie(t, "member@example.com", "password123")

	// Not a member yet.
	req := httptest.NewRequest(http.MethodGet, "/api/projects/"+projectID, nil)
	req.AddCookie(memberCookie)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member status = %d", rec.Code)
	}

	if err := env.db.AddProjectMember(context.Background(), projectID, member.ID, "member"); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/projects/"+projectID, nil)
	req.AddCookie(memberCookie)
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("member status = %d", rec.Code)
	}

	// Unauthenticated requests are rejected.
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d", rec.Code)
	}
}

func TestBuildMemoryLimitAPI(t *testing.T) {
	env := newEnv(t, nil)
	rec := env.request(t, http.MethodPost, "/api/projects", map[string]any{
		"name": "Build Memory", "slug": "build-memory", "repo_full_name": "acme/build-memory",
		"branch": "main", "host": "build.example.com", "build_mode": db.BuildModeLocal,
		"health_path": "/", "container_port": 3000, "build_memory_limit_mb": 2048,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Project map[string]any `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	build := resp.Project["build"].(map[string]any)
	if build["build_memory_limit_mb"] != float64(2048) {
		t.Fatalf("build memory response = %+v", build)
	}
	cfg, err := env.db.GetBuildConfig(context.Background(), resp.Project["id"].(string))
	if err != nil || cfg.BuildMemoryLimitMB != 2048 {
		t.Fatalf("stored build memory = %+v err=%v", cfg, err)
	}
}

func TestProjectRollbackWithoutCheckpoint(t *testing.T) {
	env := newEnv(t, nil)
	project := env.createProject(t, "acme/rollback", "main", db.BuildModeRemote, "rollback.example.com")
	rec := env.request(t, http.MethodPost, "/api/projects/"+project["id"].(string)+"/rollback", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_previous_image") {
		t.Fatalf("rollback without checkpoint = %d %s", rec.Code, rec.Body.String())
	}
}

func TestEnvValuesNeverEchoed(t *testing.T) {
	env := newEnv(t, nil)
	project := env.createProject(t, "acme/env", "main", db.BuildModeRemote, "env.example.com")
	id := project["id"].(string)
	rec := env.request(t, http.MethodPut, "/api/projects/"+id+"/env/DATABASE_URL", map[string]any{
		"value": "postgres://user:secret@db/app", "build_time": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put env = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/api/projects/"+id+"/env", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list env = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "postgres://") {
		t.Fatalf("env value echoed: %s", rec.Body.String())
	}
	value, err := env.manager.GetEnv(context.Background(), id, "DATABASE_URL")
	if err != nil || value == "" {
		t.Fatalf("env not stored: %v", err)
	}
}

func TestProjectResourceAndWebhookFields(t *testing.T) {
	env := newEnv(t, nil)
	rec := env.request(t, http.MethodPost, "/api/projects", map[string]any{
		"name": "Resource Demo", "slug": "resource-demo", "repo_full_name": "acme/resources",
		"branch": "main", "host": "resource.example.com", "build_mode": db.BuildModeRemote,
		"health_path": "/", "container_port": 3000,
		"memory_limit_mb": 768, "cpu_cores": 1.5, "pids_limit": 256,
		"webhook_branch": "release", "webhook_secret": "hook-secret",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "hook-secret") {
		t.Fatalf("webhook secret echoed: %s", rec.Body.String())
	}
	var resp struct {
		Project map[string]any `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	projectID := resp.Project["id"].(string)
	build, err := env.db.GetBuildConfig(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	if build.MemoryLimitMB != 768 || build.MemoryBytes != 768<<20 ||
		build.CPUCores != 1.5 || build.NanoCPUs != 1_500_000_000 || build.PidsLimit != 256 {
		t.Fatalf("stored resource limits = %+v", build)
	}
	project, err := env.db.GetProject(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	if project.WebhookBranch != "release" || len(project.WebhookSecretEnc) == 0 {
		t.Fatalf("stored webhook metadata = %+v", project)
	}
	if bytes.Contains(project.WebhookSecretEnc, []byte("hook-secret")) {
		t.Fatal("webhook secret stored in plaintext")
	}
	plain, err := env.manager.OpenInstance(secrets.ProjectWebhookSecretName(projectID), "webhook_secret", project.WebhookSecretEnc)
	if err != nil || string(plain) != "hook-secret" {
		t.Fatalf("webhook secret = %q err = %v", plain, err)
	}
	if redacted := env.manager.Redactor().RedactString("hook-secret"); redacted == "hook-secret" {
		t.Fatal("webhook secret is missing from the redaction index")
	}

	// Legacy byte/nano fields remain accepted.
	rec = env.request(t, http.MethodPatch, "/api/projects/"+projectID, map[string]any{
		"name": "Resource Demo", "slug": "resource-demo", "branch": "main",
		"repo_full_name": "acme/resources", "host": "resource.example.com",
		"build_mode": db.BuildModeRemote, "health_path": "/", "container_port": 3000,
		"memory_bytes": 1073741824, "nano_cpus": 2000000000, "pids_limit": 64,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy update = %d %s", rec.Code, rec.Body.String())
	}
	build, _ = env.db.GetBuildConfig(context.Background(), projectID)
	if build.MemoryLimitMB != 1024 || build.CPUCores != 2 || build.PidsLimit != 64 {
		t.Fatalf("legacy resource update = %+v", build)
	}
}

func TestGitHubManifestConversionHandler(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/conversions") {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-GitHub-Api-Version") != github.APIVersion {
			t.Errorf("api version = %q", r.Header.Get("X-GitHub-Api-Version"))
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"id": 99, "slug": "drydock-test", "client_id": "cid", "client_secret": "csecret",
			"webhook_secret": "whsec", "pem": string(pemBytes),
		})
	}))
	defer gh.Close()

	env := newEnv(t, func(_ *db.DB, _ *secrets.Manager, o *api.Options) {
		o.GitHubAPIBase = gh.URL
		o.HTTPClient = gh.Client()
	})
	rec := env.request(t, http.MethodGet, "/api/github/manifest", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		State    string         `json:"state"`
		Manifest map[string]any `json:"manifest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.State == "" || resp.Manifest["redirect_url"] == nil {
		t.Fatalf("manifest response = %+v", resp)
	}
	rec = env.request(t, http.MethodGet, "/api/github/callback?code=testcode&state="+resp.State, nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "connected=1") {
		t.Fatalf("redirect = %q", loc)
	}
	app, err := env.db.GetGitHubApp(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if app.AppID != 99 || app.Slug != "drydock-test" {
		t.Fatalf("app = %+v", app)
	}
	secretBytes, err := env.manager.OpenInstance("github_webhook_secret", "webhook_secret", app.WebhookSecretEnc)
	if err != nil || string(secretBytes) != "whsec" {
		t.Fatalf("webhook secret = %q err = %v", secretBytes, err)
	}
}

func configureWebhookApp(t *testing.T, env *testEnv, secret string) {
	t.Helper()
	enc, err := env.manager.SealInstance("github_webhook_secret", "webhook_secret", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	pemEnc, err := env.manager.SealInstance("github_app_pem", "pem", []byte("test-pem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.UpsertGitHubApp(context.Background(), db.GitHubApp{
		ID: "default", AppID: 1, Slug: "drydock", PEMEnc: pemEnc, WebhookSecretEnc: enc,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubWebhookHMACAndQueue(t *testing.T) {
	env := newEnv(t, func(d *db.DB, m *secrets.Manager, o *api.Options) {
		o.Pipeline = pipeline.New(pipeline.Options{DB: d, Secrets: m})
	})
	configureWebhookApp(t, env, "whsec")

	project := env.createProject(t, "acme/hook", "main", db.BuildModeRemote, "hook.example.com")
	projectID := project["id"].(string)
	body := []byte(`{"ref":"refs/heads/main","after":"abc123","repository":{"full_name":"acme/hook"},"installation":{"id":7}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", "delivery-1")
	req.Header.Set("X-Hub-Signature-256", "sha256=00")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", "delivery-1")
	req.Header.Set("X-Hub-Signature-256", github.SignBody([]byte("whsec"), body))
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("webhook = %d %s", rec.Code, rec.Body.String())
	}
	deps, err := env.db.ListDeployments(context.Background(), projectID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].Status != db.DeployQueued {
		t.Fatalf("deployments = %+v", deps)
	}

	// A push to another branch does not deploy.
	otherBranch := []byte(`{"ref":"refs/heads/develop","after":"def456","repository":{"full_name":"acme/hook"},"installation":{"id":7}}`)
	req = httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(otherBranch))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", "delivery-2")
	req.Header.Set("X-Hub-Signature-256", github.SignBody([]byte("whsec"), otherBranch))
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	deps, _ = env.db.ListDeployments(context.Background(), projectID, 10)
	if len(deps) != 1 {
		t.Fatalf("branch mismatch deployed: %d", len(deps))
	}

	// Replay is deduplicated.
	req = httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", "delivery-1")
	req.Header.Set("X-Hub-Signature-256", github.SignBody([]byte("whsec"), body))
	rec = httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	deps, _ = env.db.ListDeployments(context.Background(), projectID, 10)
	if len(deps) != 1 {
		t.Fatalf("replay created duplicate deployment: %d", len(deps))
	}
}

func TestGitHubWebhookPerAppSecretBranchAndCoalescing(t *testing.T) {
	env := newEnv(t, func(d *db.DB, m *secrets.Manager, o *api.Options) {
		o.Pipeline = pipeline.New(pipeline.Options{DB: d, Secrets: m})
	})
	configureWebhookApp(t, env, "global-secret")

	project := env.createProject(t, "acme/per-app", "main", db.BuildModeRemote, "app.example.com")
	projectID := project["id"].(string)
	rec := env.request(t, http.MethodPatch, "/api/projects/"+projectID, map[string]any{
		"name": project["name"], "slug": project["slug"], "branch": "main",
		"repo_full_name": "acme/per-app", "host": "app.example.com",
		"build_mode": db.BuildModeRemote, "health_path": "/", "container_port": 3000,
		"webhook_branch": "release", "webhook_secret": "per-app-secret",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update webhook = %d %s", rec.Code, rec.Body.String())
	}
	var updated struct {
		Project map[string]any `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Project["webhook_enabled"] != true || updated.Project["webhook_branch"] != "release" {
		t.Fatalf("webhook configuration = %+v", updated.Project)
	}

	body := []byte(`{"ref":"refs/heads/release","after":"abc123","repository":{"full_name":"acme/per-app"},"installation":{"id":7}}`)
	send := func(path, delivery, signature string, payload []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-Hub-Signature-256", signature)
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := send("/webhooks/github", "per-app-1", "sha256=00", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad per-app signature = %d", rec.Code)
	}
	if rec := send("/webhooks/github", "per-app-2", github.SignBody([]byte("per-app-secret"), body), body); rec.Code != http.StatusAccepted {
		t.Fatalf("per-app webhook = %d %s", rec.Code, rec.Body.String())
	}
	// Duplicate commit and a different delivery must coalesce into the queued build.
	if rec := send("/webhooks/github", "per-app-3", github.SignBody([]byte("per-app-secret"), body), body); rec.Code != http.StatusAccepted {
		t.Fatalf("duplicate webhook = %d %s", rec.Code, rec.Body.String())
	}
	deps, err := env.db.ListDeployments(context.Background(), projectID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].Status != db.DeployQueued {
		t.Fatalf("coalesced deployments = %+v", deps)
	}

	// The project branch filter overrides the default project branch.
	other := []byte(`{"ref":"refs/heads/main","after":"def456","repository":{"full_name":"acme/per-app"},"installation":{"id":7}}`)
	if rec := send("/webhooks/github", "per-app-4", github.SignBody([]byte("per-app-secret"), other), other); rec.Code != http.StatusAccepted {
		t.Fatalf("filtered webhook = %d", rec.Code)
	}
	deps, _ = env.db.ListDeployments(context.Background(), projectID, 10)
	if len(deps) != 1 {
		t.Fatalf("branch-filtered push created deployment: %+v", deps)
	}
}

func TestSSEStreamsRedactedLogs(t *testing.T) {
	var pipe *pipeline.Pipeline
	env := newEnv(t, func(d *db.DB, m *secrets.Manager, o *api.Options) {
		pipe = pipeline.New(pipeline.Options{DB: d, Secrets: m})
		o.Pipeline = pipe
	})

	project := env.createProject(t, "acme/logs", "main", db.BuildModeRemote, "logs.example.com")
	projectID := project["id"].(string)
	if err := env.manager.SetEnv(context.Background(), projectID, "API_TOKEN", "tok_super_secret", false); err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: projectID, Status: db.DeployQueued, ImageRef: "app:1"}
	if err := env.db.CreateDeployment(context.Background(), dep); err != nil {
		t.Fatal(err)
	}
	redactor, err := env.manager.NewRedactor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sink := logstream.NewSink(env.db, pipe.Hub(), redactor, dep.ID, "stdout")
	_, _ = sink.Write([]byte("connecting with tok_super_secret\n"))
	sink.Close()

	ts := httptest.NewServer(env.handler)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/deployments/"+dep.ID+"/logs/stream", nil)
	req.AddCookie(env.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)
	var got strings.Builder
	for i := 0; i < 6; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		got.WriteString(line)
		if strings.HasPrefix(line, "data:") {
			break
		}
	}
	output := got.String()
	if strings.Contains(output, "tok_super_secret") {
		t.Fatalf("secret leaked in SSE: %s", output)
	}
	if !strings.Contains(output, "[REDACTED]") {
		t.Fatalf("redaction marker missing: %s", output)
	}
}

func TestSSERequiresProjectAccess(t *testing.T) {
	env := newEnv(t, nil)
	project := env.createProject(t, "acme/private", "main", db.BuildModeRemote, "private.example.com")
	dep := &db.Deployment{ProjectID: project["id"].(string), Status: db.DeployQueued}
	if err := env.db.CreateDeployment(context.Background(), dep); err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("password123")
	if _, err := env.db.CreateUser(context.Background(), "other@example.com", "Other", hash, "member"); err != nil {
		t.Fatal(err)
	}
	cookie := env.loginCookie(t, "other@example.com", "password123")
	req := httptest.NewRequest(http.MethodGet, "/api/deployments/"+dep.ID+"/logs/stream", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stream access = %d", rec.Code)
	}
}

func TestSecureCookieBehindTLSProxy(t *testing.T) {
	env := newEnv(t, nil)
	body := []byte(`{"email":"admin@example.com","password":"password123"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || !cookies[0].Secure {
		t.Fatalf("secure cookie missing: %+v", cookies)
	}
}

func TestAdminOnlyMaintenance(t *testing.T) {
	env := newEnv(t, nil)
	hash, _ := auth.HashPassword("password123")
	if _, err := env.db.CreateUser(context.Background(), "member2@example.com", "Member", hash, "member"); err != nil {
		t.Fatal(err)
	}
	cookie := env.loginCookie(t, "member2@example.com", "password123")
	req := httptest.NewRequest(http.MethodPost, "/api/gc", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member GC status = %d", rec.Code)
	}
}

type noopDeployer struct{}

func (noopDeployer) Deploy(_ context.Context, req deploy.Request) (*db.Deployment, error) {
	return &db.Deployment{ID: req.DeploymentID, ProjectID: req.ProjectID, Status: db.DeployActive}, nil
}

func TestBuildWebhookQueuesRemoteImage(t *testing.T) {
	var pipe *pipeline.Pipeline
	env := newEnv(t, func(d *db.DB, m *secrets.Manager, o *api.Options) {
		pipe = pipeline.New(pipeline.Options{DB: d, Secrets: m, Deployer: noopDeployer{}})
		o.Pipeline = pipe
	})
	defer pipe.Wait()
	configureWebhookApp(t, env, "whsec")
	project := env.createProject(t, "acme/ci", "main", db.BuildModeRemote, "ci.example.com")
	projectID := project["id"].(string)
	body := []byte(`{"project":"` + project["slug"].(string) + `","image":"ghcr.io/acme/ci:abc123","commit":"abc123","branch":"main"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/build", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Drydock-Signature", github.SignBody([]byte("whsec"), body))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("build webhook = %d %s", rec.Code, rec.Body.String())
	}
	deps, err := env.db.ListDeployments(context.Background(), projectID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].ImageRef != "ghcr.io/acme/ci:abc123" {
		t.Fatalf("deployments = %+v", deps)
	}
}

func TestSetupTokenStableAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(dir, "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	key := bytes.Repeat([]byte{5}, crypto.KeySize)
	cipher, _ := crypto.NewCipher(key)
	manager := secrets.New(d, cipher)
	tokenFile := filepath.Join(dir, "setup-token")
	first, err := api.New(api.Options{DB: d, Secrets: manager, Version: "test", SetupTokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	second, err := api.New(api.Options{DB: d, Secrets: manager, Version: "test", SetupTokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	if first.SetupToken() == "" || first.SetupToken() != second.SetupToken() {
		t.Fatalf("setup token changed across restart: %q then %q", first.SetupToken(), second.SetupToken())
	}
	info, err := os.Stat(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %04o", info.Mode().Perm())
	}
}
