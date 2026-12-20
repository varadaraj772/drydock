package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/auth"
	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/gc"
	"github.com/varadaraj772/drydock/internal/github"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/templates"
)

const setupTokenSetting = "setup_token_hash"

// Options wires the API server.
type Options struct {
	DB         *db.DB
	Secrets    *secrets.Manager
	Caddy      *caddy.Client
	Docker     *docker.Client
	Pipeline   *pipeline.Pipeline
	Services   *addons.Manager
	Registries *registry.Manager
	Notifier   *notify.Manager
	Backups    *backup.Manager
	GC         *gc.Collector
	Templates  *templates.Service
	Nodes      *node.Manager
	Version    string
	Logger     *slog.Logger

	SetupToken     string
	SetupTokenFile string
	SelfUpstream   string
	PublicURL      string
	TOMLPath       string

	GitHubAPIBase string
	GitHubWebBase string
	HTTPClient    *http.Client
	Config        config.Config
}

// Server is the HTTP API.
type Server struct {
	db          *db.DB
	secrets     *secrets.Manager
	caddy       *caddy.Client
	docker      *docker.Client
	pipeline    *pipeline.Pipeline
	services    *addons.Manager
	registries  *registry.Manager
	notifier    *notify.Manager
	backups     *backup.Manager
	gc          *gc.Collector
	templateSvc *templates.Service
	nodes       *node.Manager
	version     string
	log         *slog.Logger
	opts        Options

	sessions *auth.Sessions
	limiter  *auth.RateLimiter
	http     *http.Client

	setupMu    sync.Mutex
	setupToken string
}

// New builds the API server and prepares the bootstrap token when needed.
func New(opts Options) (*Server, error) {
	if opts.DB == nil || opts.Secrets == nil {
		return nil, errors.New("api: database and secrets are required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.GitHubAPIBase == "" {
		opts.GitHubAPIBase = github.DefaultAPIBase
	}
	if opts.GitHubWebBase == "" {
		opts.GitHubWebBase = "https://github.com"
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 25 * time.Second}
	}
	if opts.Backups != nil {
		if opts.Backups.Secrets == nil {
			opts.Backups.SetSecrets(opts.Secrets)
		}
		if opts.Backups.Notifier == nil && opts.Notifier != nil {
			opts.Backups.Notifier = opts.Notifier
		}
	}
	s := &Server{
		db:         opts.DB,
		secrets:    opts.Secrets,
		caddy:      opts.Caddy,
		docker:     opts.Docker,
		pipeline:   opts.Pipeline,
		services:   opts.Services,
		registries: opts.Registries,
		notifier:   opts.Notifier,
		backups:    opts.Backups,
		gc:         opts.GC,
		nodes:      opts.Nodes,
		version:    opts.Version,
		log:        opts.Logger,
		opts:       opts,
		sessions:   auth.NewSessions(opts.DB),
		limiter:    auth.NewRateLimiter(5, 15*time.Minute),
		http:       opts.HTTPClient,
	}
	if err := s.prepareSetup(context.Background()); err != nil {
		return nil, err
	}
	s.templateSvc = opts.Templates
	if s.templateSvc == nil {
		templateOpts := templates.Options{
			DB: s.db, Secrets: s.secrets, Logger: s.log,
		}
		if s.services != nil {
			templateOpts.Services = s.services
		}
		if s.pipeline != nil {
			templateOpts.Deployer = s.pipeline
		}
		s.templateSvc = templates.NewService(templateOpts)
	}
	return s, nil
}

// SetupToken returns the one-time bootstrap token when setup is pending.
func (s *Server) SetupToken() string { return s.setupToken }

func (s *Server) prepareSetup(ctx context.Context) error {
	users, err := s.db.CountUsers(ctx)
	if err != nil {
		return err
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if users > 0 {
		_ = s.db.DeleteSetting(ctx, setupTokenSetting)
		if s.opts.SetupTokenFile != "" {
			_ = os.Remove(s.opts.SetupTokenFile)
		}
		return nil
	}
	token := s.opts.SetupToken
	if token == "" && s.opts.SetupTokenFile != "" {
		if existing, err := os.ReadFile(s.opts.SetupTokenFile); err == nil {
			token = strings.TrimSpace(string(existing))
		}
	}
	if token == "" {
		var raw [24]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return err
		}
		token = base64.RawURLEncoding.EncodeToString(raw[:])
	}
	sum := sha256.Sum256([]byte(token))
	if err := s.db.PutSetting(ctx, setupTokenSetting, sum[:]); err != nil {
		return err
	}
	if s.opts.SetupTokenFile != "" {
		if err := writeSecretFile(s.opts.SetupTokenFile, []byte(token+"\n")); err != nil {
			return fmt.Errorf("api: write setup token: %w", err)
		}
	}
	s.setupToken = token
	return nil
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	mux.HandleFunc("GET /api/setup/status", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.Handle("GET /api/auth/me", s.protect(s.handleMe))

	mux.HandleFunc("GET /api/agent/connect", s.handleAgentConnect)

	mux.Handle("GET /api/system/info", s.protect(s.handleSystemInfo))
	mux.Handle("GET /api/system/doctor", s.admin(s.handleSystemDoctor))
	mux.Handle("GET /api/servers", s.admin(s.handleListServers))
	mux.Handle("POST /api/servers", s.admin(s.handleCreateServer))
	mux.Handle("DELETE /api/servers/{id}", s.admin(s.handleDeleteServer))
	mux.Handle("POST /api/system/prune", s.admin(s.handleSystemPrune))
	mux.Handle("GET /api/services", s.admin(s.handleListServices))
	mux.Handle("POST /api/services", s.admin(s.handleCreateService))
	mux.Handle("GET /api/services/{id}", s.admin(s.handleGetService))
	mux.Handle("PATCH /api/services/{id}", s.admin(s.handleUpdateService))
	mux.Handle("DELETE /api/services/{id}", s.admin(s.handleDeleteService))
	mux.Handle("GET /api/services/{id}/status", s.admin(s.handleServiceStatus))
	mux.Handle("POST /api/services/{id}/{action}", s.admin(s.handleServiceAction))
	mux.Handle("POST /api/gc", s.admin(s.handleGC))
	mux.Handle("GET /api/state/export", s.admin(s.handleStateExport))
	mux.Handle("POST /api/state/restore", s.admin(s.handleStateRestore))

	mux.Handle("GET /api/registries", s.admin(s.handleListRegistries))
	mux.Handle("POST /api/registries", s.admin(s.handleCreateRegistry))
	mux.Handle("PATCH /api/registries/{id}", s.admin(s.handleUpdateRegistry))
	mux.Handle("DELETE /api/registries/{id}", s.admin(s.handleDeleteRegistry))
	mux.Handle("GET /api/notifications", s.admin(s.handleListNotifications))
	mux.Handle("POST /api/notifications", s.admin(s.handleCreateNotification))
	mux.Handle("PATCH /api/notifications/{id}", s.admin(s.handleUpdateNotification))
	mux.Handle("DELETE /api/notifications/{id}", s.admin(s.handleDeleteNotification))
	mux.Handle("POST /api/notifications/{id}/test", s.admin(s.handleTestNotification))
	mux.Handle("GET /api/backups", s.admin(s.handleListBackups))
	mux.Handle("GET /api/backups/config", s.admin(s.handleGetBackupConfig))
	mux.Handle("PUT /api/backups/config", s.admin(s.handleUpdateBackupConfig))
	mux.Handle("POST /api/backups/run", s.admin(s.handleRunBackup))
	mux.Handle("POST /api/backups/test-s3", s.admin(s.handleTestS3))
	mux.Handle("GET /api/domains/check", s.admin(s.handleDomainCheck))
	mux.Handle("POST /api/compose/preview", s.admin(s.handleComposePreview))
	mux.Handle("POST /api/compose/apply", s.admin(s.handleComposeApply))
	mux.Handle("GET /api/templates", s.protect(s.handleListTemplates))
	mux.Handle("GET /api/templates/{id}", s.protect(s.handleGetTemplate))
	mux.Handle("POST /api/templates/{id}/deploy", s.protect(s.handleDeployTemplate))

	mux.Handle("GET /api/github/status", s.protect(s.handleGitHubStatus))
	mux.Handle("GET /api/github/manifest", s.admin(s.handleGitHubManifest))
	mux.Handle("GET /api/github/callback", s.admin(s.handleGitHubCallback))
	mux.Handle("GET /api/github/installations", s.admin(s.handleGitHubInstallations))
	mux.Handle("GET /api/github/installations/{id}/repos", s.admin(s.handleGitHubRepos))
	mux.Handle("GET /api/github/installations/{id}/repos/{owner}/{repo}/branches", s.admin(s.handleGitHubBranches))
	mux.HandleFunc("POST /api/webhooks/github", s.handleGitHubWebhook)
	mux.HandleFunc("POST /webhooks/github", s.handleGitHubWebhook)
	mux.HandleFunc("POST /api/webhooks/build", s.handleBuildWebhook)

	mux.Handle("GET /api/projects", s.protect(s.handleListProjects))
	mux.Handle("POST /api/projects", s.protect(s.handleCreateProject))
	mux.Handle("GET /api/projects/{id}", s.protect(s.handleGetProject))
	mux.Handle("PATCH /api/projects/{id}", s.protect(s.handleUpdateProject))
	mux.Handle("DELETE /api/projects/{id}", s.protect(s.handleDeleteProject))
	mux.Handle("GET /api/projects/{id}/env", s.protect(s.handleListEnv))
	mux.Handle("PUT /api/projects/{id}/env/{key}", s.protect(s.handlePutEnv))
	mux.Handle("DELETE /api/projects/{id}/env/{key}", s.protect(s.handleDeleteEnv))
	mux.Handle("PUT /api/projects/{id}/route", s.protect(s.handlePutRoute))
	mux.Handle("GET /api/projects/{id}/deployments", s.protect(s.handleListDeployments))
	mux.Handle("POST /api/projects/{id}/deployments", s.protect(s.handleTriggerDeployment))
	mux.Handle("POST /api/projects/{id}/deploy-image", s.protect(s.handleDeployImage))
	mux.Handle("POST /api/projects/{id}/reload", s.protect(s.handleProjectReload))
	mux.Handle("GET /api/projects/{id}/metrics", s.protect(s.handleProjectMetrics))
	mux.Handle("GET /api/projects/{id}/workflow", s.protect(s.handleWorkflow))
	mux.Handle("POST /api/projects/{id}/rollback", s.protect(s.handleProjectRollback))
	mux.Handle("GET /api/projects/{id}/services", s.protect(s.handleProjectServices))
	mux.Handle("POST /api/projects/{id}/services", s.protect(s.handleLinkService))
	mux.Handle("DELETE /api/projects/{id}/services/{serviceID}", s.protect(s.handleUnlinkService))

	mux.Handle("GET /api/deployments/{id}", s.protect(s.handleGetDeployment))
	mux.Handle("POST /api/deployments/{id}/rollback", s.protect(s.handleRollback))
	mux.Handle("GET /api/deployments/{id}/logs/stream", s.protect(s.handleLogStream))
	mux.Handle("GET /api/deployments/{id}/logs", s.protect(s.handleLogs))

	mux.HandleFunc("GET /", s.handleSPA)
	return s.middleware(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	status := "ok"
	code := http.StatusOK
	dbStatus := "ok"
	if err := s.db.Ping(ctx); err != nil {
		status, dbStatus, code = "degraded", "unavailable", http.StatusServiceUnavailable
		s.log.Error("health check failed", "err", err)
	}
	writeJSON(w, code, map[string]any{
		"status":   status,
		"version":  s.version,
		"database": dbStatus,
		"setup":    s.isSetupComplete(ctx),
		"time":     time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if v := recover(); v != nil {
				s.log.Error("panic serving request", "method", r.Method, "path", r.URL.Path,
					"panic", v, "stack", string(debug.Stack()))
				if !rec.wrote {
					writeJSON(rec, http.StatusInternalServerError, map[string]string{"error": "internal error"})
				}
			}
			s.log.Debug("request", "method", r.Method, "path", r.URL.Path,
				"status", rec.status, "duration", time.Since(start).String())
		}()
		h := rec.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(rec, r.Body, 5<<20)
		next.ServeHTTP(rec, r)
	})
}

// --- authentication and setup ---

type contextKey int

const userContextKey contextKey = 1

func (s *Server) protect(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := s.sessions.User(r.Context(), r)
		if err != nil {
			if errors.Is(err, auth.ErrUnauthorized) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
				return
			}
			s.serverError(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
	})
}

func (s *Server) admin(next http.HandlerFunc) http.Handler {
	return s.protect(func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r).Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin access required"})
			return
		}
		next(w, r)
	})
}

func currentUser(r *http.Request) *db.User {
	user, _ := r.Context().Value(userContextKey).(*db.User)
	return user
}

func (s *Server) isSetupComplete(ctx context.Context) bool {
	n, err := s.db.CountUsers(ctx)
	return err == nil && n > 0
}

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	initialized := s.isSetupComplete(ctx)
	_, appErr := s.db.GetGitHubApp(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"initialized":      initialized,
		"needs_setup":      !initialized,
		"github_connected": appErr == nil,
		"version":          s.version,
	})
}

type setupRequest struct {
	Token       string `json:"token"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	Password    string `json:"password"`
	PanelDomain string `json:"panel_domain"`
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if s.isSetupComplete(ctx) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "setup is already complete"})
		return
	}
	var req setupRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	stored, err := s.db.GetSetting(ctx, setupTokenSetting)
	if err != nil {
		s.serverError(w, err)
		return
	}
	sum := sha256.Sum256([]byte(req.Token))
	if subtle.ConstantTimeCompare(sum[:], stored) != 1 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid setup token"})
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if !strings.Contains(email, "@") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid email"})
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	user, err := s.db.CreateUser(ctx, email, strings.TrimSpace(req.Name), hash, "admin")
	if err != nil {
		s.serverError(w, err)
		return
	}
	_ = s.db.DeleteSetting(ctx, setupTokenSetting)
	if s.opts.SetupTokenFile != "" {
		_ = os.Remove(s.opts.SetupTokenFile)
	}
	s.setupToken = ""
	if domain := strings.TrimSpace(req.PanelDomain); domain != "" {
		_ = s.db.PutSetting(ctx, "panel_domain", []byte(domain))
		if s.caddy != nil {
			if err := s.caddy.EnsureRoute(ctx, caddy.Route{ProjectID: "panel", Host: domain, Upstream: s.selfUpstream()}); err != nil {
				s.log.Warn("panel domain route failed", "domain", domain, "err", err)
			}
		}
	}
	if err := s.sessions.Create(ctx, w, r, user.ID); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": userDTO(user)})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key := auth.LoginKey(r, req.Email)
	if !s.limiter.Allow(key) {
		w.Header().Set("Retry-After", strconv.Itoa(s.limiter.RetryAfter(key)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many login attempts"})
		return
	}
	user, err := s.db.GetUserByEmail(r.Context(), req.Email)
	if err != nil || !auth.CheckPassword(user.PasswordHash, req.Password) {
		s.limiter.Fail(key)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
		return
	}
	s.limiter.Reset(key)
	if err := s.sessions.Create(r.Context(), w, r, user.ID); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": userDTO(user)})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.sessions.Destroy(r.Context(), w, r); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": userDTO(currentUser(r))})
}

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, appErr := s.db.GetGitHubApp(ctx)
	panelDomain := ""
	if value, err := s.db.GetSetting(ctx, "panel_domain"); err == nil {
		panelDomain = string(value)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.version,
		"github_connected": appErr == nil,
		"panel_domain":     panelDomain,
		"user":             userDTO(currentUser(r)),
	})
}

func (s *Server) projectAccess(w http.ResponseWriter, r *http.Request, projectID string) bool {
	allowed, err := s.db.UserCanAccessProject(r.Context(), currentUser(r).ID, projectID)
	if err != nil {
		s.serverError(w, err)
		return false
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "project access denied"})
		return false
	}
	return true
}

func (s *Server) deploymentAccess(w http.ResponseWriter, r *http.Request, deploymentID string) (*db.Deployment, bool) {
	dep, err := s.db.GetDeployment(r.Context(), deploymentID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "deployment not found"})
			return nil, false
		}
		s.serverError(w, err)
		return nil, false
	}
	if !s.projectAccess(w, r, dep.ProjectID) {
		return nil, false
	}
	return dep, true
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	s.log.Error("api error", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func decodeJSON(r *http.Request, v any) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("content type must be application/json")
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid json: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) baseURL(r *http.Request) string {
	if s.opts.PublicURL != "" {
		return strings.TrimRight(s.opts.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

func (s *Server) selfUpstream() string {
	if s.opts.SelfUpstream != "" {
		return s.opts.SelfUpstream
	}
	return "127.0.0.1:8080"
}

func writeSecretFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func readAllLimited(r io.Reader, max int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, max))
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func randomState() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashState(state string) []byte {
	sum := sha256.Sum256([]byte(state))
	return sum[:]
}
