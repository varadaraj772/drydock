package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/github"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
)

const (
	manifestStateSetting   = "github_manifest_state"
	manifestExpiresSetting = "github_manifest_expires"
)

type githubStatusDTO struct {
	Connected     bool               `json:"connected"`
	AppID         int64              `json:"app_id,omitempty"`
	Slug          string             `json:"slug,omitempty"`
	Installations []githubInstallDTO `json:"installations"`
}

type githubInstallDTO struct {
	ID           int64  `json:"id"`
	AccountLogin string `json:"account_login"`
	AccountType  string `json:"account_type"`
}

func (s *Server) handleGitHubStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	app, err := s.db.GetGitHubApp(ctx)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeJSON(w, http.StatusOK, githubStatusDTO{Installations: []githubInstallDTO{}})
			return
		}
		s.serverError(w, err)
		return
	}
	installs, err := s.db.ListGitHubInstallations(ctx)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := githubStatusDTO{Connected: true, AppID: app.AppID, Slug: app.Slug}
	for _, i := range installs {
		out.Installations = append(out.Installations, githubInstallDTO{
			ID: i.InstallationID, AccountLogin: i.AccountLogin, AccountType: i.AccountType,
		})
	}
	if out.Installations == nil {
		out.Installations = []githubInstallDTO{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGitHubManifest(w http.ResponseWriter, r *http.Request) {
	state, err := randomState()
	if err != nil {
		s.serverError(w, err)
		return
	}
	ctx := r.Context()
	expires := strconv.FormatInt(time.Now().Add(15*time.Minute).Unix(), 10)
	if err := s.db.PutSetting(ctx, manifestStateSetting, hashState(state)); err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.db.PutSetting(ctx, manifestExpiresSetting, []byte(expires)); err != nil {
		s.serverError(w, err)
		return
	}
	manifest := github.BuildManifest(s.baseURL(r), "Drydock")
	writeJSON(w, http.StatusOK, map[string]any{
		"action":   strings.TrimRight(s.opts.GitHubWebBase, "/") + "/settings/apps/new",
		"state":    state,
		"manifest": manifest,
	})
}

func (s *Server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		s.redirectGitHub(w, r, "missing GitHub callback parameters")
		return
	}
	ctx := r.Context()
	stored, err := s.db.GetSetting(ctx, manifestStateSetting)
	if err != nil {
		s.redirectGitHub(w, r, "GitHub manifest state was not found or expired")
		return
	}
	sum := hashState(state)
	if subtle.ConstantTimeCompare(sum, stored) != 1 {
		s.redirectGitHub(w, r, "GitHub manifest state did not match")
		return
	}
	expiresRaw, _ := s.db.GetSetting(ctx, manifestExpiresSetting)
	expires, _ := strconv.ParseInt(string(expiresRaw), 10, 64)
	if time.Now().Unix() > expires {
		s.redirectGitHub(w, r, "GitHub manifest state expired")
		return
	}
	_ = s.db.DeleteSetting(ctx, manifestStateSetting)
	_ = s.db.DeleteSetting(ctx, manifestExpiresSetting)

	app, err := github.ConvertManifest(ctx, s.http, s.opts.GitHubAPIBase, code)
	if err != nil {
		s.log.Error("manifest conversion failed", "err", err)
		s.redirectGitHub(w, r, "GitHub App conversion failed")
		return
	}
	if _, err := github.ParsePrivateKey([]byte(app.PEM)); err != nil {
		s.redirectGitHub(w, r, "GitHub returned an invalid private key")
		return
	}
	pemEnc, err := s.secrets.SealInstance("github_app_pem", "pem", []byte(app.PEM))
	if err != nil {
		s.serverError(w, err)
		return
	}
	webhookEnc, err := s.secrets.SealInstance("github_webhook_secret", "webhook_secret", []byte(app.WebhookSecret))
	if err != nil {
		s.serverError(w, err)
		return
	}
	var clientSecretEnc []byte
	if app.ClientSecret != "" {
		clientSecretEnc, _ = s.secrets.SealInstance("github_client_secret", "client_secret", []byte(app.ClientSecret))
	}
	if err := s.db.UpsertGitHubApp(ctx, db.GitHubApp{
		ID: "default", AppID: app.ID, Slug: app.Slug, PEMEnc: pemEnc,
		WebhookSecretEnc: webhookEnc, ClientID: app.ClientID, ClientSecretEnc: clientSecretEnc,
	}); err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.secrets.Refresh(ctx); err != nil {
		s.log.Warn("refresh redaction index after GitHub App install failed", "err", err)
	}
	http.Redirect(w, r, "/github?connected=1", http.StatusFound)
}

func (s *Server) redirectGitHub(w http.ResponseWriter, r *http.Request, message string) {
	http.Redirect(w, r, "/github?error="+url.QueryEscape(message), http.StatusFound)
}

func (s *Server) githubClient(ctx context.Context) (*github.Client, *db.GitHubApp, error) {
	app, err := s.db.GetGitHubApp(ctx)
	if err != nil {
		return nil, nil, err
	}
	pem, err := s.secrets.OpenInstance("github_app_pem", "pem", app.PEMEnc)
	if err != nil {
		return nil, nil, err
	}
	client, err := github.New(app.AppID, pem)
	if err != nil {
		return nil, nil, err
	}
	client.HTTP = s.http
	client.APIBase = s.opts.GitHubAPIBase
	return client, app, nil
}

func (s *Server) handleGitHubInstallations(w http.ResponseWriter, r *http.Request) {
	client, _, err := s.githubClient(r.Context())
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "GitHub App is not connected"})
			return
		}
		s.serverError(w, err)
		return
	}
	installs, err := client.ListInstallations(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	for _, item := range installs {
		_ = s.db.UpsertGitHubInstallation(r.Context(), db.GitHubInstallation{
			InstallationID: item.ID, AccountLogin: item.Account.Login, AccountType: item.Account.Type,
		})
	}
	saved, err := s.db.ListGitHubInstallations(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]githubInstallDTO, 0, len(saved))
	for _, i := range saved {
		out = append(out, githubInstallDTO{ID: i.InstallationID, AccountLogin: i.AccountLogin, AccountType: i.AccountType})
	}
	writeJSON(w, http.StatusOK, map[string]any{"installations": out})
}

func (s *Server) handleGitHubRepos(w http.ResponseWriter, r *http.Request) {
	installationID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid installation id"})
		return
	}
	client, _, err := s.githubClient(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	token, _, err := client.InstallationToken(r.Context(), installationID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	repos, err := client.ListRepositories(r.Context(), token)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]map[string]any, 0, len(repos))
	for _, repo := range repos {
		out = append(out, map[string]any{
			"full_name": repo.FullName, "name": repo.Name, "private": repo.Private,
			"default_branch": repo.DefaultBranch, "html_url": repo.HTMLURL, "clone_url": repo.CloneURL,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": out})
}

func (s *Server) handleGitHubBranches(w http.ResponseWriter, r *http.Request) {
	installationID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid installation id"})
		return
	}
	client, _, err := s.githubClient(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	token, _, err := client.InstallationToken(r.Context(), installationID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	branches, err := client.ListBranches(r.Context(), token, r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]string, 0, len(branches))
	for _, b := range branches {
		out = append(out, b.Name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"branches": out})
}

func (s *Server) webhookSecret(ctx context.Context) ([]byte, error) {
	app, err := s.db.GetGitHubApp(ctx)
	if err != nil {
		return nil, err
	}
	return s.secrets.OpenInstance("github_webhook_secret", "webhook_secret", app.WebhookSecretEnc)
}

func (s *Server) webhookSecretsForEvent(ctx context.Context, fullName string) ([][]byte, error) {
	var secretCandidates [][]byte
	if fullName != "" {
		if project, err := s.projectForRepo(ctx, fullName); err == nil && len(project.WebhookSecretEnc) > 0 {
			plain, err := s.secrets.OpenInstance(
				secrets.ProjectWebhookSecretName(project.ID), "webhook_secret", project.WebhookSecretEnc,
			)
			if err != nil {
				return nil, err
			}
			secretCandidates = append(secretCandidates, plain)
		}
	}
	if global, err := s.webhookSecret(ctx); err == nil {
		secretCandidates = append(secretCandidates, global)
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	if len(secretCandidates) == 0 {
		return nil, errors.New("no webhook secret configured")
	}
	return secretCandidates, nil
}

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := readAllLimited(r.Body, 5<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	ctx := r.Context()
	event := r.Header.Get("X-GitHub-Event")

	var push *github.PushEvent
	var run *github.WorkflowRunEvent
	fullName := ""
	switch event {
	case "push":
		push = &github.PushEvent{}
		if err := json.Unmarshal(body, push); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid push payload"})
			return
		}
		fullName = push.Repository.FullName
	case "workflow_run":
		run = &github.WorkflowRunEvent{}
		if err := json.Unmarshal(body, run); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid workflow_run payload"})
			return
		}
		fullName = run.Repository.FullName
	}

	candidates, err := s.webhookSecretsForEvent(ctx, fullName)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "GitHub webhook is not configured"})
		return
	}
	header := r.Header.Get("X-Hub-Signature-256")
	verified := false
	for _, candidate := range candidates {
		if github.VerifySignature(candidate, body, header) {
			verified = true
			break
		}
	}
	if !verified {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}

	delivery := r.Header.Get("X-GitHub-Delivery")
	fresh, err := s.db.RecordWebhookDelivery(ctx, delivery)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if !fresh {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "duplicate"})
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	switch event {
	case "push":
		s.handlePushEvent(w, r, push)
	case "workflow_run":
		s.handleWorkflowRun(w, r, run)
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored"})
	}
}

func (s *Server) projectForRepo(ctx context.Context, fullName string) (*db.Project, error) {
	return s.db.FindProjectByRepoFullName(ctx, fullName)
}

func (s *Server) handlePushEvent(w http.ResponseWriter, r *http.Request, push *github.PushEvent) {
	ctx := r.Context()
	project, err := s.projectForRepo(ctx, push.Repository.FullName)
	if err != nil {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "no matching project"})
		return
	}
	branch := project.Branch
	if project.WebhookBranch != "" {
		branch = project.WebhookBranch
	}
	if !project.AutoDeploy || github.BranchFromRef(push.Ref) != branch {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "branch or auto deploy disabled"})
		return
	}
	if project.InstallationID != nil && push.Installation != nil && *project.InstallationID != push.Installation.ID {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "installation mismatch"})
		return
	}
	commit := push.After
	if commit == "" && push.HeadCommit != nil {
		commit = push.HeadCommit.ID
	}
	if commit == "" || strings.Trim(commit, "0") == "" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "branch deletion or empty commit"})
		return
	}
	var dep *db.Deployment
	if projectRepoMode(ctx, s.db, project.ID) == db.BuildModeRemote {
		dep, err = s.pipeline.QueueRemote(ctx, project.ID, commit)
	} else {
		dep, err = s.pipeline.BuildAndDeploy(ctx, project.ID, commit)
	}
	if err != nil {
		s.log.Error("webhook deploy failed", "project", project.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not queue deployment"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment_id": dep.ID})
}

func projectRepoMode(ctx context.Context, database *db.DB, projectID string) string {
	cfg, err := database.GetBuildConfig(ctx, projectID)
	if err != nil {
		return db.BuildModeRemote
	}
	return cfg.BuildMode
}

func (s *Server) handleWorkflowRun(w http.ResponseWriter, r *http.Request, run *github.WorkflowRunEvent) {
	if run.Action != "completed" || run.WorkflowRun.Conclusion != "success" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "workflow not successful"})
		return
	}
	ctx := r.Context()
	project, err := s.projectForRepo(ctx, run.Repository.FullName)
	if err != nil {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "no matching project"})
		return
	}
	if run.WorkflowRun.HeadBranch != project.Branch {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "branch mismatch"})
		return
	}
	image := builder.RemoteImageRef(run.Repository.FullName, run.WorkflowRun.HeadSHA)
	dep, err := s.pipeline.AcceptRemote(ctx, project.ID, run.WorkflowRun.HeadSHA, image)
	if err != nil {
		s.log.Error("workflow_run deploy failed", "project", project.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not queue deployment"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment_id": dep.ID})
}

type buildWebhook struct {
	Project string `json:"project"`
	Image   string `json:"image"`
	Commit  string `json:"commit"`
	Branch  string `json:"branch"`
}

func (s *Server) handleBuildWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := readAllLimited(r.Body, 2<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	ctx := r.Context()
	secret, err := s.webhookSecret(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "GitHub App is not configured"})
		return
	}
	if !github.VerifySignature(secret, body, r.Header.Get("X-Drydock-Signature")) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	var req buildWebhook
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Project == "" || req.Image == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "project and image are required"})
		return
	}
	project, err := s.db.GetProjectBySlug(ctx, req.Project)
	if err != nil {
		project, err = s.db.GetProject(ctx, req.Project)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "project not found"})
			return
		}
	}
	if req.Branch != "" && req.Branch != project.Branch {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "branch mismatch"})
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	delivery := fmt.Sprintf("build:%s:%s:%s", project.ID, req.Commit, req.Image)
	if fresh, _ := s.db.RecordWebhookDelivery(ctx, delivery); !fresh {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "duplicate"})
		return
	}
	dep, err := s.pipeline.AcceptRemote(ctx, project.ID, req.Commit, req.Image)
	if err != nil {
		if errors.Is(err, pipeline.ErrRemoteBuild) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "project is not configured for remote builds"})
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment_id": dep.ID})
}
