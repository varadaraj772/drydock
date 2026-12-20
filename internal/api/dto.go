package api

import (
	"time"

	"github.com/varadaraj772/drydock/internal/db"
)

type userDTOType struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

func userDTO(u *db.User) userDTOType {
	if u == nil {
		return userDTOType{}
	}
	return userDTOType{ID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role, CreatedAt: u.CreatedAt}
}

type buildDTO struct {
	Mode               string   `json:"mode"`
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
	CapAdd             []string `json:"cap_add,omitempty"`
}

func buildDTOFrom(b *db.BuildConfig) buildDTO {
	if b == nil {
		return buildDTO{Volumes: []string{}}
	}
	volumes := append([]string{}, b.Volumes...)
	if volumes == nil {
		volumes = []string{}
	}
	capAdd := append([]string{}, b.CapAdd...)
	if len(capAdd) == 0 {
		capAdd = nil
	}
	return buildDTO{
		Mode: b.BuildMode, DockerfilePath: b.DockerfilePath, InstallCmd: b.InstallCmd,
		BuildCmd: b.BuildCmd, StartCmd: b.StartCmd, OutputDir: b.OutputDir,
		HealthPath: b.HealthPath, ContainerPort: b.ContainerPort,
		MemoryBytes: b.MemoryBytes, NanoCPUs: b.NanoCPUs,
		MemoryLimitMB: b.MemoryLimitMB, CPUCores: b.CPUCores, PidsLimit: b.PidsLimit,
		BuildMemoryLimitMB: b.BuildMemoryLimitMB, Volumes: volumes, CapAdd: capAdd,
	}
}

type routeDTO struct {
	Host                string `json:"host"`
	CurrentDeploymentID string `json:"current_deployment_id,omitempty"`
}

func routeDTOFrom(r *db.Route) *routeDTO {
	if r == nil {
		return nil
	}
	return &routeDTO{Host: r.Host, CurrentDeploymentID: r.CurrentDeploymentID}
}

type deploymentDTO struct {
	ID                   string    `json:"id"`
	ProjectID            string    `json:"project_id"`
	Status               string    `json:"status"`
	CommitSHA            string    `json:"commit_sha"`
	ImageRef             string    `json:"image_ref"`
	ImageID              string    `json:"image_id"`
	ContainerID          string    `json:"container_id"`
	HostPort             int       `json:"host_port"`
	PreviousDeploymentID string    `json:"previous_deployment_id,omitempty"`
	Error                string    `json:"error,omitempty"`
	FailureReason        string    `json:"failure_reason,omitempty"`
	FailureExitCode      int       `json:"failure_exit_code,omitempty"`
	FailureOOMKilled     bool      `json:"failure_oom_killed,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

func deploymentDTOFrom(d *db.Deployment) deploymentDTO {
	if d == nil {
		return deploymentDTO{}
	}
	return deploymentDTO{
		ID: d.ID, ProjectID: d.ProjectID, Status: d.Status, CommitSHA: d.CommitSHA,
		ImageRef: d.ImageRef, ImageID: d.ImageID, ContainerID: d.ContainerID,
		HostPort: d.HostPort, PreviousDeploymentID: d.PreviousDeploymentID,
		Error: d.Error, FailureReason: d.FailureReason, FailureExitCode: d.FailureExitCode,
		FailureOOMKilled: d.FailureOOMKilled, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
}

type projectDTO struct {
	ID                       string         `json:"id"`
	Name                     string         `json:"name"`
	Slug                     string         `json:"slug"`
	RepoURL                  string         `json:"repo_url"`
	RepoFullName             string         `json:"repo_full_name"`
	Branch                   string         `json:"branch"`
	OwnerID                  string         `json:"owner_id"`
	InstallationID           *int64         `json:"installation_id,omitempty"`
	AutoDeploy               bool           `json:"auto_deploy"`
	WebhookBranch            string         `json:"webhook_branch,omitempty"`
	WebhookEnabled           bool           `json:"webhook_enabled"`
	SourceType               string         `json:"source_type"`
	ImageRef                 string         `json:"image_ref,omitempty"`
	RegistryID               string         `json:"registry_id,omitempty"`
	PreviousHealthyImageRef  string         `json:"previous_healthy_image_ref,omitempty"`
	PreviousHealthyImageID   string         `json:"previous_healthy_image_id,omitempty"`
	PreviousHealthyCommitSHA string         `json:"previous_healthy_commit_sha,omitempty"`
	ServerID                 string         `json:"server_id"`
	Build                    buildDTO       `json:"build"`
	Route                    *routeDTO      `json:"route,omitempty"`
	Active                   *deploymentDTO `json:"active_deployment,omitempty"`
	CreatedAt                time.Time      `json:"created_at"`
	UpdatedAt                time.Time      `json:"updated_at"`
}

func sourceType(value string) string {
	if value == "" {
		return db.SourceGit
	}
	return value
}

func serverIDOrLocal(value string) string {
	if value == "" {
		return db.ServerModeLocal
	}
	return value
}

func projectDTOFrom(p *db.Project, build *db.BuildConfig, route *db.Route, active *db.Deployment) projectDTO {
	dto := projectDTO{
		ID: p.ID, Name: p.Name, Slug: p.Slug, RepoURL: p.RepoURL, RepoFullName: p.RepoFullName,
		Branch: p.Branch, OwnerID: p.OwnerID, InstallationID: p.InstallationID,
		AutoDeploy:               p.AutoDeploy,
		WebhookBranch:            p.WebhookBranch,
		WebhookEnabled:           len(p.WebhookSecretEnc) > 0,
		SourceType:               sourceType(p.SourceType),
		ImageRef:                 p.ImageRef,
		RegistryID:               p.RegistryID,
		PreviousHealthyImageRef:  p.PreviousHealthyImageRef,
		PreviousHealthyImageID:   p.PreviousHealthyImageID,
		PreviousHealthyCommitSHA: p.PreviousHealthyCommit,
		ServerID:                 serverIDOrLocal(p.ServerID),
		Build:                    buildDTOFrom(build), Route: routeDTOFrom(route),
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	if active != nil {
		a := deploymentDTOFrom(active)
		dto.Active = &a
	}
	return dto
}
