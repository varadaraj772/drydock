// Package mcp exposes Drydock through the Model Context Protocol over stdio.
// Tool responses never return environment values, passwords or webhook URLs.
// Dynamic results pass through the secret redactor; static embedded template
// metadata redacts its generated-secret placeholders explicitly.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	diag "github.com/varadaraj772/drydock/internal/doctor"
	"github.com/varadaraj772/drydock/internal/domaincheck"
	"github.com/varadaraj772/drydock/internal/metrics"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/prune"
	"github.com/varadaraj772/drydock/internal/redact"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/templates"
)

// ProtocolVersion is the MCP revision implemented here.
const ProtocolVersion = "2024-11-05"

const (
	defaultLogLines = 200
	maxLogLines     = 500
	maxLogLineBytes = 4096
)

// Deps wires the MCP server to the daemon's components.
type Deps struct {
	DB       *db.DB
	Docker   *docker.Client
	Caddy    *caddy.Client
	Services *addons.Manager
	Pipeline *pipeline.Pipeline
	Secrets  *secrets.Manager
	Config   config.Config
	Version  string
	Logger   *slog.Logger
}

// Server serves JSON-RPC 2.0 MCP requests.
type Server struct {
	deps Deps
	log  *slog.Logger
}

// New builds an MCP server.
func New(deps Deps) *Server {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return &Server{deps: deps, log: deps.Logger}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Serve reads newline-delimited JSON-RPC messages until EOF or cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	encoder := json.NewEncoder(out)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = encoder.Encode(response{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		resp, send := s.handle(ctx, req)
		if send {
			if err := encoder.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func (s *Server) handle(ctx context.Context, req request) (response, bool) {
	resp := response{JSONRPC: "2.0", ID: req.ID}
	notify := len(req.ID) == 0 || string(req.ID) == "null"
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{"name": "drydock", "version": s.deps.Version},
		}
	case "notifications/initialized", "notifications/cancelled", "initialized":
		return resp, false
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": tools()}
	case "tools/call":
		result, err := s.callTool(ctx, req.Params)
		if err != nil {
			resp.Result = callResult{
				Content: []content{{Type: "text", Text: s.redactString(err.Error())}},
				IsError: true,
			}
		} else {
			resp.Result = result
		}
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	return resp, !notify
}

func (s *Server) callTool(ctx context.Context, raw json.RawMessage) (callResult, error) {
	var params toolCallParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return callResult{}, fmt.Errorf("invalid tool parameters: %w", err)
	}
	if params.Name == "" {
		return callResult{}, errors.New("tool name is required")
	}
	args := params.Arguments
	var value any
	var err error
	switch params.Name {
	case "doctor":
		value, err = s.doctor(ctx)
	case "list_projects":
		value, err = s.listProjects(ctx)
	case "get_project":
		value, err = s.getProject(ctx, args)
	case "get_deployment_logs":
		value, err = s.getDeploymentLogs(ctx, args)
	case "list_services":
		value, err = s.listServices(ctx)
	case "domain_check":
		value, err = s.domainCheck(ctx, args)
	case "trigger_deploy":
		value, err = s.triggerDeploy(ctx, args)
	case "deploy_image":
		value, err = s.deployImage(ctx, args)
	case "rollback_project":
		value, err = s.rollbackProject(ctx, args)
	case "reload_project":
		value, err = s.reloadProject(ctx, args)
	case "get_project_metrics":
		value, err = s.getProjectMetrics(ctx, args)
	case "service_lifecycle":
		value, err = s.serviceLifecycle(ctx, args)
	case "prune_preview":
		value, err = s.prunePreview(ctx, args)
	case "list_templates":
		value, err = s.listTemplates()
	case "list_servers":
		value, err = s.listServers(ctx)
	default:
		return callResult{}, fmt.Errorf("unknown tool %q", params.Name)
	}
	if err != nil {
		return callResult{}, err
	}
	text, err := s.encodeResult(params.Name, value)
	if err != nil {
		return callResult{}, err
	}
	return callResult{Content: []content{{Type: "text", Text: text}}}, nil
}

func (s *Server) encodeResult(toolName string, value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode result: %w", err)
	}
	// Template output is static embedded registry metadata with generated-secret
	// placeholders explicitly redacted in listTemplates. Running it through the
	// shared project-env redactor would mask ordinary defaults such as port
	// numbers and TZ values whenever a project uses the same value.
	if toolName == "list_templates" {
		return string(data), nil
	}
	return s.redactString(string(data)), nil
}

func (s *Server) redactString(value string) string {
	if s.deps.Secrets == nil || s.deps.Secrets.Redactor() == nil {
		return value
	}
	return s.deps.Secrets.Redactor().RedactString(value)
}

func (s *Server) resolveProject(ctx context.Context, idOrSlug string) (*db.Project, error) {
	value := strings.TrimSpace(idOrSlug)
	if value == "" {
		return nil, errors.New("project is required")
	}
	project, err := s.deps.DB.GetProject(ctx, value)
	if err == nil {
		return project, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	project, err = s.deps.DB.GetProjectBySlug(ctx, value)
	if err != nil {
		return nil, fmt.Errorf("project %q not found", value)
	}
	return project, nil
}

func projectSummary(p *db.Project) map[string]any {
	out := map[string]any{
		"id": p.ID, "name": p.Name, "slug": p.Slug, "source_type": p.SourceType,
		"repo_full_name": p.RepoFullName, "branch": p.Branch, "image_ref": p.ImageRef,
		"auto_deploy": p.AutoDeploy, "created_at": p.CreatedAt, "updated_at": p.UpdatedAt,
	}
	if p.RegistryID != "" {
		out["registry_id"] = p.RegistryID
	}
	return out
}

func deploymentSummary(d *db.Deployment) map[string]any {
	if d == nil {
		return nil
	}
	return map[string]any{
		"id": d.ID, "status": d.Status, "commit_sha": d.CommitSHA, "image_ref": d.ImageRef,
		"image_id": d.ImageID, "host_port": d.HostPort, "error": d.Error,
		"created_at": d.CreatedAt, "updated_at": d.UpdatedAt,
	}
}

func (s *Server) listProjects(ctx context.Context) (any, error) {
	projects, err := s.deps.DB.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(projects))
	for i := range projects {
		entry := projectSummary(&projects[i])
		if route, err := s.deps.DB.GetRoute(ctx, projects[i].ID); err == nil {
			entry["host"] = route.Host
		}
		if active, err := s.deps.DB.ActiveDeployment(ctx, projects[i].ID); err == nil {
			entry["active_deployment"] = deploymentSummary(active)
		}
		out = append(out, entry)
	}
	return map[string]any{"projects": out}, nil
}

func (s *Server) getProject(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project string `json:"project"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	out := projectSummary(project)
	if build, err := s.deps.DB.GetBuildConfig(ctx, project.ID); err == nil {
		out["build"] = map[string]any{
			"mode": build.BuildMode, "dockerfile_path": build.DockerfilePath,
			"install_cmd": build.InstallCmd, "build_cmd": build.BuildCmd,
			"start_cmd": build.StartCmd, "output_dir": build.OutputDir,
			"health_path": build.HealthPath, "container_port": build.ContainerPort,
			"memory_bytes": build.MemoryBytes, "nano_cpus": build.NanoCPUs,
			"build_memory_limit_mb": build.BuildMemoryLimitMB,
		}
	}
	if route, err := s.deps.DB.GetRoute(ctx, project.ID); err == nil {
		out["route"] = map[string]any{"host": route.Host}
	}
	if active, err := s.deps.DB.ActiveDeployment(ctx, project.ID); err == nil {
		out["active_deployment"] = deploymentSummary(active)
	}
	return map[string]any{"project": out}, nil
}

func (s *Server) getDeploymentLogs(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project      string `json:"project"`
		DeploymentID string `json:"deployment_id"`
		Limit        int    `json:"limit"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	deploymentID := strings.TrimSpace(args.DeploymentID)
	if deploymentID == "" {
		deployments, err := s.deps.DB.ListDeployments(ctx, project.ID, 1)
		if err != nil || len(deployments) == 0 {
			return nil, errors.New("project has no deployments")
		}
		deploymentID = deployments[0].ID
	}
	dep, err := s.deps.DB.GetDeployment(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	if dep.ProjectID != project.ID {
		return nil, errors.New("deployment does not belong to project")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultLogLines
	}
	if limit > maxLogLines {
		limit = maxLogLines
	}
	entries, err := s.deps.DB.ListLogs(ctx, dep.ID, 0, limit+1)
	if err != nil {
		return nil, err
	}
	truncated := len(entries) > limit
	if truncated {
		entries = entries[:limit]
	}
	logs := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		line := entry.Line
		if len(line) > maxLogLineBytes {
			line = line[:maxLogLineBytes] + " [truncated]"
		}
		logs = append(logs, map[string]any{
			"seq": entry.Seq, "stream": entry.Stream, "line": line,
			"created_at": entry.CreatedAt,
		})
	}
	return map[string]any{
		"deployment": deploymentSummary(dep),
		"logs":       logs,
		"returned":   len(logs),
		"truncated":  truncated,
	}, nil
}

func (s *Server) listServices(ctx context.Context) (any, error) {
	if s.deps.Services == nil {
		return nil, errors.New("database services are not configured")
	}
	services, err := s.deps.Services.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(services))
	for i := range services {
		service := &services[i]
		status := s.deps.Services.Status(ctx, service)
		linked, _ := s.deps.Services.LinkedProjectIDs(ctx, service.ID)
		out = append(out, map[string]any{
			"id": service.ID, "name": service.Name, "engine": service.Engine,
			"image": service.Image, "host": addons.Hostname(service.Name),
			"port": addons.DefaultPort(service.Engine), "state": status.State,
			"host_port": status.HostPort, "error": status.Error,
			"linked_projects": linked, "volume_name": service.VolumeName,
		})
	}
	return map[string]any{"services": out}, nil
}

func (s *Server) domainCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Domain      string   `json:"domain"`
		ExpectedIPs []string `json:"expected_ips"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	var caddyProbe domaincheck.CaddyProbe
	if s.deps.Caddy != nil {
		caddyProbe = s.deps.Caddy
	}
	report := domaincheck.Run(ctx, domaincheck.Options{
		Domain: args.Domain, ExpectedIPs: args.ExpectedIPs, Caddy: caddyProbe,
	})
	return report, nil
}

func (s *Server) triggerDeploy(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project   string `json:"project"`
		CommitSHA string `json:"commit_sha"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.deps.Pipeline == nil {
		return nil, errors.New("deployment engine is not configured")
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	var dep *db.Deployment
	if project.SourceType == db.SourceImage {
		dep, err = s.deps.Pipeline.DeployProjectImage(ctx, project.ID)
	} else {
		dep, err = s.deps.Pipeline.BuildAndDeploy(ctx, project.ID, strings.TrimSpace(args.CommitSHA))
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"deployment": deploymentSummary(dep)}, nil
}

func (s *Server) deployImage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project  string `json:"project"`
		ImageRef string `json:"image_ref"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.deps.Pipeline == nil {
		return nil, errors.New("deployment engine is not configured")
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	imageRef := strings.TrimSpace(args.ImageRef)
	if imageRef == "" {
		return nil, errors.New("image_ref is required")
	}
	if project.ImageRef != imageRef || project.SourceType != db.SourceImage {
		project.ImageRef = imageRef
		project.SourceType = db.SourceImage
		if err := s.deps.DB.UpdateProject(ctx, project); err != nil {
			return nil, err
		}
	}
	dep, err := s.deps.Pipeline.DeployImage(ctx, project.ID, imageRef, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{"deployment": deploymentSummary(dep)}, nil
}

func (s *Server) rollbackProject(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project string `json:"project"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.deps.Pipeline == nil {
		return nil, errors.New("deployment engine is not configured")
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	dep, err := s.deps.Pipeline.RollbackProject(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"deployment": deploymentSummary(dep)}, nil
}

func (s *Server) reloadProject(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project string `json:"project"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.deps.Pipeline == nil {
		return nil, errors.New("deployment engine is not configured")
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	dep, err := s.deps.Pipeline.ReloadProject(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"deployment": deploymentSummary(dep)}, nil
}

func (s *Server) getProjectMetrics(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Project string `json:"project"`
		Window  string `json:"window"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	project, err := s.resolveProject(ctx, args.Project)
	if err != nil {
		return nil, err
	}
	return metrics.Query(ctx, s.deps.DB, project.ID, strings.TrimSpace(args.Window))
}

func (s *Server) serviceLifecycle(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Service string `json:"service"`
		Action  string `json:"action"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.deps.Services == nil {
		return nil, errors.New("database services are not configured")
	}
	service, err := s.deps.Services.Get(ctx, args.Service)
	if err != nil {
		return nil, err
	}
	switch args.Action {
	case "start":
		err = s.deps.Services.Start(ctx, service)
	case "stop":
		err = s.deps.Services.Stop(ctx, service)
	case "restart":
		err = s.deps.Services.Restart(ctx, service)
	case "status":
		// no-op
	default:
		return nil, fmt.Errorf("unsupported action %q; use start, stop, restart or status", args.Action)
	}
	if err != nil {
		return nil, err
	}
	status := s.deps.Services.Status(ctx, service)
	return map[string]any{
		"service": map[string]any{
			"id": service.ID, "name": service.Name, "engine": service.Engine,
			"state": status.State, "host_port": status.HostPort, "error": status.Error,
		},
	}, nil
}

func (s *Server) prunePreview(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		IncludeBuildCache bool `json:"include_build_cache"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.deps.Docker == nil {
		return nil, errors.New("Docker client is not configured")
	}
	// Always a read-only dry run: prune_preview never removes images or cache.
	report, err := prune.Run(ctx, s.deps.DB, prune.NewDockerRuntime(s.deps.Docker), prune.Options{
		DryRun: true, IncludeBuildCache: args.IncludeBuildCache, Logger: s.log,
	})
	if err != nil {
		return nil, err
	}
	return report, nil
}

func (s *Server) listServers(ctx context.Context) (any, error) {
	if s.deps.DB == nil {
		return nil, errors.New("database is not configured")
	}
	servers, err := s.deps.DB.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(servers))
	for i := range servers {
		server := &servers[i]
		entry := map[string]any{
			"id": server.ID, "name": server.Name, "mode": server.Mode,
			"status": server.Status,
		}
		if !server.LastSeenAt.IsZero() {
			entry["last_seen_at"] = server.LastSeenAt.UTC().Format(time.RFC3339)
		}
		out = append(out, entry)
	}
	return map[string]any{"servers": out}, nil
}

func (s *Server) listTemplates() (any, error) {
	list, err := templates.All()
	if err != nil {
		return nil, err
	}
	out := make([]templates.Template, 0, len(list))
	for _, template := range list {
		clean := template
		clean.CapAdd = append([]string(nil), template.CapAdd...)
		clean.Volumes = append([]string(nil), template.Volumes...)
		clean.RequiredAddons = append([]string(nil), template.RequiredAddons...)
		clean.EnvDefaults = make(map[string]string, len(template.EnvDefaults))
		for key, value := range template.EnvDefaults {
			if templates.IsSecretPlaceholder(value) {
				clean.EnvDefaults[key] = redact.Replacement
			} else {
				clean.EnvDefaults[key] = value
			}
		}
		out = append(out, clean)
	}
	return map[string]any{"templates": out}, nil
}

func (s *Server) doctor(ctx context.Context) (any, error) {
	report := diag.Run(ctx, diag.Options{
		Config: s.deps.Config, Docker: s.deps.Docker, Caddy: s.deps.Caddy,
		Version: s.deps.Version,
	})
	return report, nil
}

func decodeArgs(raw json.RawMessage, target any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func tools() []tool {
	object := func(properties map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	stringProp := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return []tool{
		{Name: "doctor", Description: "Run host, Docker, Caddy, database and master key diagnostics.", InputSchema: object(map[string]any{})},
		{Name: "list_projects", Description: "List projects with their active deployment and host.", InputSchema: object(map[string]any{})},
		{Name: "get_project", Description: "Get one project, its build settings, route and active deployment.", InputSchema: object(map[string]any{
			"project": stringProp("Project ID or slug."),
		}, "project")},
		{Name: "get_deployment_logs", Description: "Read redacted logs for a project deployment. Defaults to the newest deployment.", InputSchema: object(map[string]any{
			"project":       stringProp("Project ID or slug."),
			"deployment_id": stringProp("Optional deployment ID."),
			"limit":         map[string]any{"type": "integer", "description": "Maximum lines. Default 200, capped at 500."},
		}, "project")},
		{Name: "list_services", Description: "List optional database services and their runtime state.", InputSchema: object(map[string]any{})},
		{Name: "domain_check", Description: "Check DNS A/AAAA records, ports 80 and 443, Caddy and the TLS certificate.", InputSchema: object(map[string]any{
			"domain":       stringProp("Domain name."),
			"expected_ips": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional expected IP addresses."},
		}, "domain")},
		{Name: "trigger_deploy", Description: "Queue a deployment. Image projects deploy their configured image.", InputSchema: object(map[string]any{
			"project":    stringProp("Project ID or slug."),
			"commit_sha": stringProp("Optional commit SHA for source builds."),
		}, "project")},
		{Name: "deploy_image", Description: "Deploy a prebuilt OCI image reference to a project.", InputSchema: object(map[string]any{
			"project":   stringProp("Project ID or slug."),
			"image_ref": stringProp("Image reference such as ghcr.io/owner/app:tag."),
		}, "project", "image_ref")},
		{Name: "rollback_project", Description: "Redeploy the previous healthy image for a project.", InputSchema: object(map[string]any{
			"project": stringProp("Project ID or slug."),
		}, "project")},
		{Name: "reload_project", Description: "Reload config and secrets on the active local image with a zero-downtime blue/green swap.", InputSchema: object(map[string]any{
			"project": stringProp("Project ID or slug."),
		}, "project")},
		{Name: "get_project_metrics", Description: "Return bounded CPU and memory samples plus recent crash and rollback events.", InputSchema: object(map[string]any{
			"project": stringProp("Project ID or slug."),
			"window":  stringProp("Window such as 1h, 6h or 24h. Defaults to 1h."),
		}, "project")},
		{Name: "service_lifecycle", Description: "Start, stop, restart or inspect an optional database service.", InputSchema: object(map[string]any{
			"service": stringProp("Service name or ID."),
			"action":  map[string]any{"type": "string", "enum": []string{"start", "stop", "restart", "status"}},
		}, "service", "action")},
		{Name: "prune_preview", Description: "Read-only dry-run report of reclaimable dangling images and optional unused build cache. Never deletes anything.", InputSchema: object(map[string]any{
			"include_build_cache": map[string]any{"type": "boolean", "description": "Include unused BuildKit cache in the reclaimable estimate."},
		})},
		{Name: "list_templates", Description: "List the embedded one-click application templates with images, ports, resource caps, volumes, env defaults and required add-ons. Read-only.", InputSchema: object(map[string]any{})},
		{Name: "list_servers", Description: "List managed Docker and Caddy nodes with name, mode, status and last-seen timestamp. Secrets and tokens are never returned.", InputSchema: object(map[string]any{})},
	}
}
