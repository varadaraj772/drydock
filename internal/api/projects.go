package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func (s *Server) validateRegistry(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if s.registries == nil {
		return errors.New("registry credentials are not configured")
	}
	if _, err := s.registries.Get(ctx, id); err != nil {
		return fmt.Errorf("registry %s was not found", id)
	}
	return nil
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.db.ListProjectsForUser(r.Context(), currentUser(r).ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]projectDTO, 0, len(projects))
	for i := range projects {
		out = append(out, s.projectView(r.Context(), &projects[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
}

func (s *Server) projectView(ctx context.Context, p *db.Project) projectDTO {
	build, _ := s.db.GetBuildConfig(ctx, p.ID)
	route, _ := s.db.GetRoute(ctx, p.ID)
	active, _ := s.db.ActiveDeployment(ctx, p.ID)
	return projectDTOFrom(p, build, route, active)
}

type projectUpsertRequest struct {
	Name           string  `json:"name"`
	Slug           string  `json:"slug"`
	RepoURL        string  `json:"repo_url"`
	RepoFullName   string  `json:"repo_full_name"`
	Branch         string  `json:"branch"`
	Host           string  `json:"host"`
	InstallationID *int64  `json:"installation_id"`
	AutoDeploy     *bool   `json:"auto_deploy"`
	WebhookBranch  *string `json:"webhook_branch"`
	WebhookSecret  *string `json:"webhook_secret"`
	SourceType     string  `json:"source_type"`
	ImageRef       string  `json:"image_ref"`
	RegistryID     string  `json:"registry_id"`
	ServerID       string  `json:"server_id"`

	BuildMode          string   `json:"build_mode"`
	DockerfilePath     string   `json:"dockerfile_path"`
	InstallCmd         string   `json:"install_cmd"`
	BuildCmd           string   `json:"build_cmd"`
	StartCmd           string   `json:"start_cmd"`
	OutputDir          string   `json:"output_dir"`
	HealthPath         string   `json:"health_path"`
	ContainerPort      int      `json:"container_port"`
	MemoryBytes        int64    `json:"memory_bytes"`
	NanoCPUs           int64    `json:"nano_cpus"`
	MemoryLimitMB      int64    `json:"memory_limit_mb"`
	CPUCores           float64  `json:"cpu_cores"`
	PidsLimit          int64    `json:"pids_limit"`
	BuildMemoryLimitMB int64    `json:"build_memory_limit_mb"`
	Volumes            []string `json:"volumes"`
	CapAdd             []string `json:"cap_add"`
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req projectUpsertRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	slug := slugify(req.Slug)
	if slug == "" {
		slug = slugify(req.Name)
	}
	if slug == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a valid slug is required"})
		return
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "host is required"})
		return
	}
	repoFull := strings.TrimSpace(req.RepoFullName)
	repoURL := strings.TrimSpace(req.RepoURL)
	if repoFull == "" && repoURL != "" {
		repoFull = repoFullNameFromURL(repoURL)
	}
	if repoURL == "" && repoFull != "" {
		repoURL = "https://github.com/" + repoFull + ".git"
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = "main"
	}
	if req.BuildMode == "" {
		req.BuildMode = db.BuildModeRemote
	}
	if req.BuildMode != db.BuildModeLocal && req.BuildMode != db.BuildModeRemote {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "build_mode must be local or remote"})
		return
	}
	req.SourceType = strings.TrimSpace(req.SourceType)
	if req.SourceType == "" {
		req.SourceType = db.SourceGit
	}
	req.ImageRef = strings.TrimSpace(req.ImageRef)
	if req.SourceType != db.SourceGit && req.SourceType != db.SourceImage {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source_type must be git or image"})
		return
	}
	if req.SourceType == db.SourceImage && req.ImageRef == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "image_ref is required for image projects"})
		return
	}
	if err := s.validateRegistry(r.Context(), req.RegistryID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	serverID, err := s.resolveServerID(r.Context(), req.ServerID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	build, err := buildFromRequest(req, "")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	ctx := r.Context()
	project, err := s.db.CreateProject(ctx, req.Name, slug, repoURL, branch, currentUser(r).ID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "project name or slug already exists"})
			return
		}
		s.serverError(w, err)
		return
	}
	project.RepoFullName = repoFull
	project.InstallationID = req.InstallationID
	project.SourceType = req.SourceType
	project.ImageRef = req.ImageRef
	project.RegistryID = strings.TrimSpace(req.RegistryID)
	project.ServerID = serverID
	if req.AutoDeploy != nil {
		project.AutoDeploy = *req.AutoDeploy
	}
	webhookChanged := false
	if req.WebhookBranch != nil {
		project.WebhookBranch = strings.TrimSpace(*req.WebhookBranch)
	}
	if req.WebhookSecret != nil {
		enc, err := s.sealProjectWebhook(project.ID, *req.WebhookSecret)
		if err != nil {
			s.serverError(w, err)
			return
		}
		project.WebhookSecretEnc = enc
		webhookChanged = true
	}
	if err := s.db.UpdateProject(ctx, project); err != nil {
		s.serverError(w, err)
		return
	}
	if webhookChanged {
		if err := s.secrets.Refresh(ctx); err != nil {
			s.log.Warn("refresh redaction after webhook secret failed", "err", err)
		}
	}
	build.ProjectID = project.ID
	if err := s.db.SaveBuildConfig(ctx, *build); err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.db.UpsertRoute(ctx, project.ID, host, "drydock_route_"+project.ID); err != nil {
		s.serverError(w, err)
		return
	}
	route, _ := s.db.GetRoute(ctx, project.ID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"project": projectDTOFrom(project, build, route, nil),
	})
}

func buildFromRequest(req projectUpsertRequest, projectID string) (*db.BuildConfig, error) {
	if req.DockerfilePath == "" {
		req.DockerfilePath = "Dockerfile"
	}
	if req.HealthPath == "" {
		req.HealthPath = "/"
	}
	if req.ContainerPort == 0 {
		req.ContainerPort = 3000
	}
	if req.ContainerPort < 1 || req.ContainerPort > 65535 {
		return nil, errors.New("container_port must be between 1 and 65535")
	}
	if req.MemoryLimitMB <= 0 && req.MemoryBytes > 0 {
		req.MemoryLimitMB = req.MemoryBytes / (1 << 20)
	}
	if req.MemoryLimitMB <= 0 {
		req.MemoryLimitMB = 512
	}
	if req.MemoryLimitMB < 16 {
		return nil, errors.New("memory_limit_mb must be at least 16")
	}
	req.MemoryBytes = req.MemoryLimitMB << 20
	if req.CPUCores <= 0 && req.NanoCPUs > 0 {
		req.CPUCores = float64(req.NanoCPUs) / 1_000_000_000
	}
	if req.CPUCores <= 0 {
		req.CPUCores = 1
	}
	if req.CPUCores < 0.1 {
		return nil, errors.New("cpu_cores must be at least 0.1")
	}
	req.NanoCPUs = int64(math.Round(req.CPUCores * 1_000_000_000))
	if req.PidsLimit < 0 {
		return nil, errors.New("pids_limit cannot be negative")
	}
	if req.BuildMemoryLimitMB < 0 {
		return nil, errors.New("build_memory_limit_mb cannot be negative")
	}
	volumes := make([]string, 0, len(req.Volumes))
	seenVolumes := make(map[string]struct{}, len(req.Volumes))
	for _, raw := range req.Volumes {
		target := strings.TrimSpace(raw)
		if !docker.ValidateVolumePath(target) {
			return nil, fmt.Errorf("invalid volume path %q: use an absolute clean container path", raw)
		}
		if _, exists := seenVolumes[target]; exists {
			return nil, fmt.Errorf("duplicate volume path %q", target)
		}
		seenVolumes[target] = struct{}{}
		volumes = append(volumes, target)
	}
	capAdd := make([]string, 0, len(req.CapAdd))
	seenCaps := make(map[string]struct{}, len(req.CapAdd))
	for _, raw := range req.CapAdd {
		capability := strings.TrimSpace(raw)
		if err := docker.ValidateCapAdd(capability); err != nil {
			return nil, err
		}
		if _, exists := seenCaps[capability]; exists {
			return nil, fmt.Errorf("duplicate cap_add %q", capability)
		}
		seenCaps[capability] = struct{}{}
		capAdd = append(capAdd, capability)
	}
	path := req.HealthPath
	if !strings.HasPrefix(path, "/") && path != "tcp" {
		if !strings.HasPrefix(path, "tcp://") && !strings.HasPrefix(path, "http") {
			path = "/" + path
		}
	}
	return &db.BuildConfig{
		ProjectID: projectID, BuildMode: req.BuildMode, DockerfilePath: req.DockerfilePath,
		InstallCmd: req.InstallCmd, BuildCmd: req.BuildCmd, StartCmd: req.StartCmd,
		OutputDir: req.OutputDir, HealthPath: path, ContainerPort: req.ContainerPort,
		MemoryBytes: req.MemoryBytes, NanoCPUs: req.NanoCPUs,
		MemoryLimitMB: req.MemoryLimitMB, CPUCores: req.CPUCores, PidsLimit: req.PidsLimit,
		BuildMemoryLimitMB: req.BuildMemoryLimitMB, Volumes: volumes, CapAdd: capAdd,
	}, nil
}

func (s *Server) resolveServerID(ctx context.Context, input string) (string, error) {
	value := strings.TrimSpace(input)
	if value == "" || value == db.ServerModeLocal {
		return db.ServerModeLocal, nil
	}
	server, err := s.db.GetServer(ctx, value)
	if errors.Is(err, db.ErrNotFound) {
		server, err = s.db.GetServerByName(ctx, value)
	}
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", fmt.Errorf("server %q was not found", value)
		}
		return "", err
	}
	return server.ID, nil
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	project, err := s.db.GetProject(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": s.projectView(r.Context(), project)})
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	project, err := s.db.GetProject(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	var req projectUpsertRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = project.Name
	}
	if strings.TrimSpace(req.Branch) == "" {
		req.Branch = project.Branch
	}
	if req.BuildMode == "" {
		req.BuildMode = db.BuildModeRemote
	}
	if req.BuildMode != db.BuildModeLocal && req.BuildMode != db.BuildModeRemote {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "build_mode must be local or remote"})
		return
	}
	project.Name = strings.TrimSpace(req.Name)
	project.RepoURL = strings.TrimSpace(req.RepoURL)
	project.RepoFullName = strings.TrimSpace(req.RepoFullName)
	if project.RepoFullName == "" && project.RepoURL != "" {
		project.RepoFullName = repoFullNameFromURL(project.RepoURL)
	}
	project.Branch = strings.TrimSpace(req.Branch)
	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = project.SourceType
	}
	if sourceType == "" {
		sourceType = db.SourceGit
	}
	if sourceType != db.SourceGit && sourceType != db.SourceImage {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source_type must be git or image"})
		return
	}
	imageRef := strings.TrimSpace(req.ImageRef)
	if imageRef == "" && sourceType == db.SourceImage {
		imageRef = project.ImageRef
	}
	if sourceType == db.SourceImage && imageRef == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "image_ref is required for image projects"})
		return
	}
	if err := s.validateRegistry(r.Context(), req.RegistryID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(req.ServerID) != "" {
		serverID, err := s.resolveServerID(r.Context(), req.ServerID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		project.ServerID = serverID
	}
	project.SourceType = sourceType
	project.ImageRef = imageRef
	project.RegistryID = strings.TrimSpace(req.RegistryID)
	if req.InstallationID != nil {
		project.InstallationID = req.InstallationID
	}
	if req.AutoDeploy != nil {
		project.AutoDeploy = *req.AutoDeploy
	}
	webhookChanged := false
	if req.WebhookBranch != nil {
		project.WebhookBranch = strings.TrimSpace(*req.WebhookBranch)
	}
	if req.WebhookSecret != nil {
		enc, err := s.sealProjectWebhook(project.ID, *req.WebhookSecret)
		if err != nil {
			s.serverError(w, err)
			return
		}
		project.WebhookSecretEnc = enc
		webhookChanged = true
	}
	if err := s.db.UpdateProject(r.Context(), project); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "project name already exists"})
			return
		}
		s.serverError(w, err)
		return
	}
	if webhookChanged {
		if err := s.secrets.Refresh(r.Context()); err != nil {
			s.log.Warn("refresh redaction after webhook secret failed", "err", err)
		}
	}
	if req.Volumes == nil || req.CapAdd == nil {
		if existing, err := s.db.GetBuildConfig(r.Context(), project.ID); err == nil {
			if req.Volumes == nil {
				req.Volumes = append([]string(nil), existing.Volumes...)
			}
			if req.CapAdd == nil {
				req.CapAdd = append([]string(nil), existing.CapAdd...)
			}
		}
	}
	build, err := buildFromRequest(req, project.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.db.SaveBuildConfig(r.Context(), *build); err != nil {
		s.serverError(w, err)
		return
	}
	if host := strings.TrimSpace(req.Host); host != "" {
		if err := s.db.UpsertRoute(r.Context(), project.ID, host, "drydock_route_"+project.ID); err != nil {
			s.serverError(w, err)
			return
		}
		if active, err := s.db.ActiveDeployment(r.Context(), project.ID); err == nil && active.HostPort > 0 && s.caddy != nil {
			if err := s.caddy.EnsureRoute(r.Context(), caddy.Route{
				ProjectID: project.ID, Host: host, Upstream: docker.DialAddress(active.HostPort),
			}); err != nil {
				s.log.Warn("update live Caddy route failed", "project", project.ID, "err", err)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": s.projectView(r.Context(), project)})
}

func (s *Server) sealProjectWebhook(projectID, secret string) ([]byte, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil, nil
	}
	return s.secrets.SealInstance(secrets.ProjectWebhookSecretName(projectID), "webhook_secret", []byte(secret))
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	ctx := r.Context()
	if active, err := s.db.ActiveDeployment(ctx, id); err == nil && active.ContainerID != "" && s.docker != nil {
		_ = s.docker.Stop(ctx, active.ContainerID, 10*time.Second)
		_ = s.docker.Remove(ctx, active.ContainerID)
	}
	if s.caddy != nil {
		if err := s.caddy.DeleteRoute(ctx, id); err != nil {
			s.log.Warn("delete Caddy route failed", "project", id, "err", err)
		}
	}
	if err := s.db.DeleteProject(ctx, id); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListEnv(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	keys, err := s.db.ListEnvKeys(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{"key": k.Key, "build_time": k.IsBuildTime})
	}
	writeJSON(w, http.StatusOK, map[string]any{"env": out})
}

type envRequest struct {
	Value     string `json:"value"`
	BuildTime bool   `json:"build_time"`
}

func (s *Server) handlePutEnv(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	key := r.PathValue("key")
	if err := secrets.ValidateEnvKey(key); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var req envRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.secrets.SetEnv(r.Context(), id, key, req.Value, req.BuildTime); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "build_time": req.BuildTime})
}

func (s *Server) handleDeleteEnv(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	if err := s.secrets.DeleteEnv(r.Context(), id, r.PathValue("key")); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type routeRequest struct {
	Host string `json:"host"`
}

func (s *Server) handlePutRoute(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	var req routeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "host is required"})
		return
	}
	if err := s.db.UpsertRoute(r.Context(), id, host, "drydock_route_"+id); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"route": map[string]string{"host": host}})
}

func (s *Server) handleWorkflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	project, err := s.db.GetProject(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	build, err := s.db.GetBuildConfig(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if project.RepoFullName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "project has no GitHub repository"})
		return
	}
	yaml, err := builder.GenerateWorkflow(builder.WorkflowRequest{
		BaseURL: s.baseURL(r), FullName: project.RepoFullName, Branch: project.Branch,
		ProjectSlug: project.Slug, InstallCmd: build.InstallCmd, BuildCmd: build.BuildCmd, StartCmd: build.StartCmd, OutputDir: build.OutputDir,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="drydock-deploy.yml"`)
	_, _ = io.WriteString(w, yaml)
}

func repoFullNameFromURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "github.com" && host != "www.github.com" {
		return ""
	}
	path := strings.Trim(strings.TrimSuffix(parsed.Path, ".git"), "/")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

func (s *Server) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	deployments, err := s.db.ListDeployments(r.Context(), id, limit)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]deploymentDTO, 0, len(deployments))
	for i := range deployments {
		out = append(out, deploymentDTOFrom(&deployments[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": out})
}

type triggerRequest struct {
	CommitSHA string `json:"commit_sha"`
	ImageRef  string `json:"image_ref"`
}

func (s *Server) handleTriggerDeployment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	var req triggerRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	ctx := r.Context()
	project, err := s.db.GetProject(ctx, id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	var dep *db.Deployment
	if strings.TrimSpace(req.ImageRef) != "" {
		dep, err = s.pipeline.DeployImage(ctx, id, strings.TrimSpace(req.ImageRef), strings.TrimSpace(req.CommitSHA))
	} else if project.SourceType == db.SourceImage {
		dep, err = s.pipeline.DeployProjectImage(ctx, id)
	} else {
		dep, err = s.pipeline.BuildAndDeploy(ctx, id, strings.TrimSpace(req.CommitSHA))
	}
	if err != nil {
		if errors.Is(err, pipeline.ErrRemoteBuild) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "remote build project: generate the CI workflow, then let GitHub Actions notify Drydock",
				"code":  "remote_build",
			})
			return
		}
		if errors.Is(err, pipeline.ErrImageProject) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "this project deploys a prebuilt image; set an image reference or use the deploy-image endpoint",
				"code":  "image_project",
			})
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment": deploymentDTOFrom(dep)})
}

type deployImageRequest struct {
	ImageRef string `json:"image_ref"`
}

func (s *Server) handleDeployImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	var req deployImageRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	imageRef := strings.TrimSpace(req.ImageRef)
	project, err := s.db.GetProject(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if imageRef == "" {
		imageRef = strings.TrimSpace(project.ImageRef)
	}
	if imageRef == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "image_ref is required"})
		return
	}
	dep, err := s.pipeline.DeployImage(r.Context(), id, imageRef, "")
	if err != nil {
		s.serverError(w, err)
		return
	}
	if imageRef != project.ImageRef || project.SourceType != db.SourceImage {
		project.ImageRef = imageRef
		project.SourceType = db.SourceImage
		if err := s.db.UpdateProject(r.Context(), project); err != nil {
			s.log.Warn("record deployed image reference failed", "project", id, "err", err)
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment": deploymentDTOFrom(dep)})
}

func (s *Server) handleProjectRollback(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.projectAccess(w, r, id) {
		return
	}
	project, err := s.db.GetProject(r.Context(), id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if project.PreviousHealthyImageRef == "" {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "no previous healthy image is available for this project",
			"code":  "no_previous_image",
		})
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	dep, err := s.pipeline.RollbackProject(r.Context(), id)
	if err != nil {
		if errors.Is(err, pipeline.ErrNoPreviousImage) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "no previous healthy image is available for this project",
				"code":  "no_previous_image",
			})
			return
		}
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment": deploymentDTOFrom(dep)})
}

func (s *Server) handleGetDeployment(w http.ResponseWriter, r *http.Request) {
	dep, ok := s.deploymentAccess(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployment": deploymentDTOFrom(dep)})
}

func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	dep, ok := s.deploymentAccess(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deployment engine is not configured"})
		return
	}
	created, err := s.pipeline.Rollback(r.Context(), dep)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"deployment": deploymentDTOFrom(created)})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	dep, ok := s.deploymentAccess(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := s.db.ListLogs(r.Context(), dep.ID, after, limit)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": entries})
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	dep, ok := s.deploymentAccess(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if s.pipeline == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "log stream is not configured"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > after {
			after = n
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	live, unsubscribe := s.pipeline.Hub().Subscribe(dep.ID)
	defer unsubscribe()
	last := after
	writeEntry := func(entry db.LogEntry) bool {
		if entry.Seq <= last {
			return true
		}
		data, _ := json.Marshal(map[string]any{
			"seq": entry.Seq, "stream": entry.Stream, "line": entry.Line,
			"created_at": entry.CreatedAt,
		})
		if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", entry.Seq, data); err != nil {
			return false
		}
		last = entry.Seq
		return true
	}

	cursor := after
	for {
		entries, err := s.db.ListLogs(r.Context(), dep.ID, cursor, 2000)
		if err != nil {
			s.log.Warn("SSE replay failed", "deployment", dep.ID, "err", err)
			break
		}
		for _, entry := range entries {
			if !writeEntry(entry) {
				return
			}
			cursor = entry.Seq
		}
		if len(entries) < 2000 {
			break
		}
	}
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case entry := <-live:
			if !writeEntry(entry) {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
