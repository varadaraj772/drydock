package templates

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

var domainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)

// DeployInput describes a template deployment request.
type DeployInput struct {
	Name    string `json:"name"`
	Domain  string `json:"domain"`
	OwnerID string `json:"-"`
}

// DeployPlan is a side-effect free preview of a template deployment. Secret
// values are never included, only the keys that will be generated.
type DeployPlan struct {
	DryRun           bool     `json:"dry_run"`
	TemplateID       string   `json:"template_id"`
	TemplateName     string   `json:"template_name"`
	Name             string   `json:"name"`
	Slug             string   `json:"slug"`
	Domain           string   `json:"domain"`
	Image            string   `json:"image"`
	Port             int      `json:"port"`
	HealthPath       string   `json:"health_path"`
	MemoryLimitMB    int64    `json:"memory_limit_mb"`
	CPUCores         float64  `json:"cpu_cores"`
	PidsLimit        int64    `json:"pids_limit"`
	CapAdd           []string `json:"cap_add,omitempty"`
	Volumes          []string `json:"volumes"`
	RequiredAddons   []string `json:"required_addons,omitempty"`
	EnvKeys          []string `json:"env_keys"`
	GeneratedSecrets []string `json:"generated_secrets,omitempty"`
}

// AttachedAddon reports one database add-on attached to a template project.
type AttachedAddon struct {
	Engine    string `json:"engine"`
	Name      string `json:"name"`
	ServiceID string `json:"service_id"`
	Created   bool   `json:"created"`
	Reused    bool   `json:"reused"`
}

// DeployResult describes a completed template provisioning call. The raw
// Project and Deployment pointers are available to in-process callers.
type DeployResult struct {
	TemplateID       string          `json:"template_id"`
	ProjectID        string          `json:"project_id"`
	ProjectName      string          `json:"project_name"`
	ProjectSlug      string          `json:"project_slug"`
	Domain           string          `json:"domain"`
	DeploymentID     string          `json:"deployment_id,omitempty"`
	DeploymentStatus string          `json:"deployment_status,omitempty"`
	Addons           []AttachedAddon `json:"addons"`
	EnvKeys          []string        `json:"env_keys"`
	GeneratedSecrets []string        `json:"generated_secrets,omitempty"`
	Project          *db.Project     `json:"-"`
	Deployment       *db.Deployment  `json:"-"`
}

// ServiceManager is the optional database add-on surface used by templates.
type ServiceManager interface {
	ProjectServices(ctx context.Context, projectID string) ([]db.Service, error)
	List(ctx context.Context) ([]db.Service, error)
	Create(ctx context.Context, input addons.CreateInput) (*db.Service, error)
	Link(ctx context.Context, projectID, serviceID string) error
}

// ImageDeployer is the standard deployment pipeline surface.
type ImageDeployer interface {
	DeployImage(ctx context.Context, projectID, imageRef, commit string) (*db.Deployment, error)
}

// Options wires a template Service.
type Options struct {
	DB       *db.DB
	Secrets  *secrets.Manager
	Services ServiceManager
	Deployer ImageDeployer
	Logger   *slog.Logger
	Rand     io.Reader
}

// Service provisions template projects and starts their image deployments.
type Service struct {
	db       *db.DB
	secrets  *secrets.Manager
	services ServiceManager
	deployer ImageDeployer
	log      *slog.Logger
	random   io.Reader
}

// NewService builds a template service.
func NewService(opts Options) *Service {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	random := opts.Rand
	if random == nil {
		random = rand.Reader
	}
	return &Service{
		db: opts.DB, secrets: opts.Secrets, services: opts.Services,
		deployer: opts.Deployer, log: logger, random: random,
	}
}

// List returns the validated embedded templates.
func (s *Service) List() ([]Template, error) {
	return All()
}

// Get returns one embedded template.
func (s *Service) Get(id string) (*Template, error) {
	return Get(id)
}

// Preview validates deploy input and returns a dry-run plan without generating
// secrets or changing the database, Docker or Caddy.
func Preview(id string, input DeployInput) (*DeployPlan, error) {
	template, err := Get(id)
	if err != nil {
		return nil, err
	}
	plan, err := planFor(*template, input)
	if err != nil {
		return nil, err
	}
	return &plan, nil
}

// Preview is the Service method form of the package Preview function.
func (s *Service) Preview(id string, input DeployInput) (*DeployPlan, error) {
	return Preview(id, input)
}

func planFor(template Template, input DeployInput) (DeployPlan, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return DeployPlan{}, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	slug := slugify(name)
	if slug == "" {
		return DeployPlan{}, fmt.Errorf("%w: name must produce a valid project slug", ErrInvalid)
	}
	domain := strings.ToLower(strings.TrimSpace(input.Domain))
	if domain == "" {
		domain = slug + ".localhost"
	}
	if len(domain) > 253 || !domainPattern.MatchString(domain) {
		return DeployPlan{}, fmt.Errorf("%w: invalid domain %q", ErrInvalid, input.Domain)
	}
	return DeployPlan{
		DryRun: true, TemplateID: template.ID, TemplateName: template.Name,
		Name: name, Slug: slug, Domain: domain, Image: template.Image,
		Port: template.Port, HealthPath: template.HealthPath,
		MemoryLimitMB: template.MemoryLimitMB, CPUCores: template.CPUCores,
		PidsLimit:      template.PidsLimit,
		CapAdd:         append([]string{}, template.CapAdd...),
		Volumes:        append([]string{}, template.Volumes...),
		RequiredAddons: append([]string{}, template.RequiredAddons...),
		EnvKeys:        EnvKeys(template), GeneratedSecrets: GeneratedSecretKeys(template),
	}, nil
}

// Deploy creates a project from a template, encrypts generated env values,
// provisions or links required database add-ons and triggers the standard
// blue/green image deploy pipeline.
func (s *Service) Deploy(ctx context.Context, id string, input DeployInput) (*DeployResult, error) {
	template, err := Get(id)
	if err != nil {
		return nil, err
	}
	plan, err := planFor(*template, input)
	if err != nil {
		return nil, err
	}
	if s == nil || s.db == nil || s.secrets == nil {
		return nil, fmt.Errorf("%w: database and secrets are not configured", ErrUnavailable)
	}
	if s.deployer == nil {
		return nil, fmt.Errorf("%w: deployment pipeline is not configured", ErrUnavailable)
	}
	if len(template.RequiredAddons) > 0 && s.services == nil {
		return nil, fmt.Errorf("%w: database services are not configured", ErrUnavailable)
	}
	if existing, err := s.db.GetProjectBySlug(ctx, plan.Slug); err == nil && existing != nil {
		return nil, fmt.Errorf("%w: project slug %q exists", ErrConflict, plan.Slug)
	} else if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("templates: check existing project: %w", err)
	}
	env, generated, err := RenderEnv(*template, s.random)
	if err != nil {
		return nil, err
	}
	project, err := s.db.CreateProject(ctx, plan.Name, plan.Slug, "", "main", input.OwnerID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, fmt.Errorf("%w: project name or slug %q exists", ErrConflict, plan.Slug)
		}
		return nil, fmt.Errorf("templates: create project: %w", err)
	}
	cleanup := true
	defer func() {
		if !cleanup {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.db.DeleteProject(cleanupCtx, project.ID)
	}()

	project.SourceType = db.SourceImage
	project.ImageRef = template.Image
	project.AutoDeploy = false
	project.RepoURL = ""
	project.RepoFullName = ""
	project.RegistryID = ""
	if err := s.db.UpdateProject(ctx, project); err != nil {
		return nil, fmt.Errorf("templates: update project source: %w", err)
	}
	build := buildConfigFor(project.ID, *template)
	if err := s.db.SaveBuildConfig(ctx, build); err != nil {
		return nil, fmt.Errorf("templates: save build configuration: %w", err)
	}
	if err := s.db.UpsertRoute(ctx, project.ID, plan.Domain, "drydock_route_"+project.ID); err != nil {
		return nil, fmt.Errorf("templates: save route: %w", err)
	}
	for _, key := range EnvKeys(*template) {
		if err := s.secrets.SetEnv(ctx, project.ID, key, env[key], false); err != nil {
			return nil, fmt.Errorf("templates: set encrypted env %s: %w", key, err)
		}
	}
	attached, err := s.provisionAddons(ctx, project.ID, plan.Slug, *template)
	if err != nil {
		return nil, err
	}
	if err := s.db.SetProjectTemplateInitialPending(ctx, project.ID, true); err != nil {
		return nil, fmt.Errorf("templates: mark initial deployment: %w", err)
	}
	dep, err := s.deployer.DeployImage(ctx, project.ID, template.Image, "")
	if err != nil {
		return nil, fmt.Errorf("templates: trigger image deployment: %w", err)
	}
	cleanup = false
	result := &DeployResult{
		TemplateID: template.ID, ProjectID: project.ID, ProjectName: project.Name,
		ProjectSlug: project.Slug, Domain: plan.Domain, Addons: attached,
		EnvKeys: EnvKeys(*template), GeneratedSecrets: generated,
		Project: project, Deployment: dep,
	}
	if dep != nil {
		result.DeploymentID = dep.ID
		result.DeploymentStatus = dep.Status
	}
	if s.log != nil {
		s.log.Info("template deployed", "template", template.ID, "project", project.Slug,
			"deployment", result.DeploymentID, "addons", len(attached))
	}
	return result, nil
}

func (s *Service) provisionAddons(ctx context.Context, projectID, slug string, template Template) ([]AttachedAddon, error) {
	if len(template.RequiredAddons) == 0 {
		return []AttachedAddon{}, nil
	}
	if s.services == nil {
		return nil, fmt.Errorf("%w: database services are not configured", ErrUnavailable)
	}
	linked, err := s.services.ProjectServices(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("templates: list project add-ons: %w", err)
	}
	linkedByEngine := make(map[string]db.Service, len(linked))
	for i := range linked {
		if _, exists := linkedByEngine[linked[i].Engine]; !exists {
			linkedByEngine[linked[i].Engine] = linked[i]
		}
	}
	all, err := s.services.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("templates: list database services: %w", err)
	}
	usedNames := make(map[string]struct{}, len(all))
	for i := range all {
		usedNames[all[i].Name] = struct{}{}
	}
	attached := make([]AttachedAddon, 0, len(template.RequiredAddons))
	for _, engine := range template.RequiredAddons {
		if existing, ok := linkedByEngine[engine]; ok {
			attached = append(attached, AttachedAddon{
				Engine: engine, Name: existing.Name, ServiceID: existing.ID, Reused: true,
			})
			continue
		}
		var chosen *db.Service
		for i := range all {
			if all[i].Engine == engine {
				copy := all[i]
				chosen = &copy
				break
			}
		}
		created := false
		if chosen == nil {
			name := nextAddonName(slug, engine, usedNames)
			service, err := s.services.Create(ctx, addons.CreateInput{Name: name, Engine: engine})
			if err != nil {
				return nil, fmt.Errorf("templates: create %s add-on: %w", engine, err)
			}
			chosen = service
			all = append(all, *service)
			usedNames[service.Name] = struct{}{}
			created = true
		}
		if err := s.services.Link(ctx, projectID, chosen.ID); err != nil {
			return nil, fmt.Errorf("templates: link %s add-on: %w", engine, err)
		}
		attached = append(attached, AttachedAddon{
			Engine: engine, Name: chosen.Name, ServiceID: chosen.ID,
			Created: created, Reused: !created,
		})
	}
	return attached, nil
}

func nextAddonName(slug, engine string, used map[string]struct{}) string {
	base := slug
	for attempt := 1; ; attempt++ {
		suffix := "-" + engine
		if attempt > 1 {
			suffix = fmt.Sprintf("-%s-%d", engine, attempt)
		}
		maxBase := 31 - len(suffix)
		if maxBase < 1 {
			maxBase = 1
		}
		part := strings.Trim(base, "-")
		if len(part) > maxBase {
			part = strings.TrimRight(part[:maxBase], "-")
		}
		if part == "" {
			part = "app"
		}
		candidate := part + suffix
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}

func buildConfigFor(projectID string, template Template) db.BuildConfig {
	return db.BuildConfig{
		ProjectID:      projectID,
		BuildMode:      db.BuildModeRemote,
		DockerfilePath: "Dockerfile",
		HealthPath:     template.HealthPath,
		ContainerPort:  template.Port,
		MemoryBytes:    template.MemoryLimitMB << 20,
		NanoCPUs:       int64(math.Round(template.CPUCores * 1_000_000_000)),
		MemoryLimitMB:  template.MemoryLimitMB,
		CPUCores:       template.CPUCores,
		PidsLimit:      template.PidsLimit,
		Volumes:        append([]string{}, template.Volumes...),
		CapAdd:         append([]string{}, template.CapAdd...),
	}
}

func slugify(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	lastDash := false
	for _, r := range value {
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
