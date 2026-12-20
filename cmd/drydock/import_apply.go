package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/importplan"
)

type importApplyOptions struct {
	Server       string
	DaemonURL    string
	DomainSuffix string
	JSON         bool
	SkipExisting bool
}

type importApplyProject struct {
	ID             string   `json:"id,omitempty"`
	Name           string   `json:"name"`
	Slug           string   `json:"slug"`
	Host           string   `json:"host"`
	ServerID       string   `json:"server_id"`
	SourceType     string   `json:"source_type"`
	ImageRef       string   `json:"image_ref,omitempty"`
	BuildMode      string   `json:"build_mode"`
	DockerfilePath string   `json:"dockerfile_path,omitempty"`
	ContainerPort  int      `json:"container_port,omitempty"`
	CapAdd         []string `json:"cap_add,omitempty"`
	Volumes        []string `json:"volumes,omitempty"`
	EnvKeys        []string `json:"env_keys,omitempty"`
}

type importApplySummary struct {
	Source   string               `json:"source"`
	Path     string               `json:"path,omitempty"`
	Server   string               `json:"server"`
	ServerID string               `json:"server_id"`
	Projects []importApplyProject `json:"projects"`
	Skipped  []string             `json:"skipped"`
	Errors   []string             `json:"errors"`
	Warnings []string             `json:"warnings"`
}

type importApplyDraft struct {
	importApplyProject
	memoryMB int64
	cpus     float64
}

func runNormalizedImportApply(ctx context.Context, cfg config.Config, plan *importplan.Plan, opts importApplyOptions) error {
	if plan == nil {
		return errors.New("import apply requires a loaded import plan")
	}
	summary := importApplySummary{
		Source:   plan.Source,
		Path:     plan.Path,
		Server:   strings.TrimSpace(opts.Server),
		Projects: []importApplyProject{},
		Skipped:  []string{},
		Errors:   []string{},
		Warnings: append([]string{}, plan.Warnings...),
	}
	if summary.Server == "" {
		summary.Server = db.ServerModeLocal
	}
	applyErr := executeNormalizedImportApply(ctx, cfg, plan, opts, &summary)
	if applyErr != nil {
		summary.Errors = append(summary.Errors, applyErr.Error())
	}
	if opts.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(summary); err != nil && applyErr == nil {
			return err
		}
	} else {
		printImportApplySummary(summary)
	}
	return applyErr
}

func executeNormalizedImportApply(ctx context.Context, cfg config.Config, plan *importplan.Plan, opts importApplyOptions, summary *importApplySummary) error {
	if err := importplan.ValidateApply(plan); err != nil {
		return fmt.Errorf("import apply preflight failed: %w", err)
	}
	drafts, skipped, warnings, err := prepareImportApplyDrafts(plan, opts.DomainSuffix, opts.SkipExisting)
	if err != nil {
		return err
	}
	summary.Skipped = append(summary.Skipped, skipped...)
	summary.Warnings = append(summary.Warnings, warnings...)

	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()

	serverLabel := strings.TrimSpace(opts.Server)
	if serverLabel == "" {
		serverLabel = db.ServerModeLocal
	}
	serverID, err := resolveServerIDCLI(ctx, database, serverLabel)
	if err != nil {
		return err
	}
	summary.ServerID = serverID
	if server, err := database.GetServer(ctx, serverID); err == nil && strings.TrimSpace(server.Name) != "" {
		summary.Server = server.Name
	}

	existing, err := database.ListProjects(ctx)
	if err != nil {
		return err
	}
	existingSlugs := make(map[string]struct{}, len(existing))
	for i := range existing {
		existingSlugs[existing[i].Slug] = struct{}{}
	}
	pending := make([]importApplyDraft, 0, len(drafts))
	for _, draft := range drafts {
		if _, exists := existingSlugs[draft.Slug]; exists {
			if opts.SkipExisting {
				summary.Skipped = append(summary.Skipped, draft.Slug)
				summary.Warnings = append(summary.Warnings,
					fmt.Sprintf("service %s: skipped existing project slug %q", draft.Name, draft.Slug))
				continue
			}
			return fmt.Errorf("project slug %q already exists (pass --skip-existing to skip existing projects)", draft.Slug)
		}
		pending = append(pending, draft)
	}
	if len(pending) == 0 {
		return nil
	}

	session, err := newEphemeralAdminSession(ctx, database, cfg, opts.DaemonURL)
	if err != nil {
		if errors.Is(err, errNoDaemonAdmin) {
			return errors.New("import apply requires an initialized admin user for daemon API authentication")
		}
		return err
	}
	defer session.Close()

	created := make([]importApplyProject, 0, len(pending))
	for _, draft := range pending {
		project, createErr := createImportProject(ctx, session, draft, serverID)
		if createErr != nil {
			failedRollback, rollbackErr := rollbackImportProjects(ctx, session, created)
			if len(failedRollback) == 0 {
				summary.Projects = []importApplyProject{}
			} else {
				remaining := summary.Projects[:0]
				for _, item := range summary.Projects {
					if failedRollback[item.ID] {
						remaining = append(remaining, item)
					}
				}
				summary.Projects = remaining
			}
			if rollbackErr != nil {
				return fmt.Errorf("create project %s: %w (rollback also failed: %v)", draft.Slug, createErr, rollbackErr)
			}
			return fmt.Errorf("create project %s: %w", draft.Slug, createErr)
		}
		created = append(created, project)
		summary.Projects = append(summary.Projects, project)
	}
	return nil
}

func prepareImportApplyDrafts(plan *importplan.Plan, domainSuffix string, skipExisting bool) ([]importApplyDraft, []string, []string, error) {
	drafts := make([]importApplyDraft, 0, len(plan.Services))
	skipped := []string{}
	warnings := []string{}
	seen := make(map[string]string, len(plan.Services))
	for i := range plan.Services {
		service := plan.Services[i]
		slug := importSlugify(service.Name)
		if slug == "" {
			return nil, skipped, warnings, fmt.Errorf("service %q does not produce a valid project slug", service.Name)
		}
		if first, exists := seen[slug]; exists {
			if skipExisting {
				skipped = append(skipped, slug)
				warnings = append(warnings, fmt.Sprintf("service %s: skipped duplicate slug %q (already provided by %s)", service.Name, slug, first))
				continue
			}
			return nil, skipped, warnings, fmt.Errorf("duplicate project slug %q in plan (services %s and %s; pass --skip-existing to skip duplicates)", slug, first, service.Name)
		}
		seen[slug] = service.Name

		host := importRouteHost(service, slug, domainSuffix)
		volumes, err := importVolumeTargets(service.Volumes)
		if err != nil {
			return nil, skipped, warnings, fmt.Errorf("service %s: %w", service.Name, err)
		}
		capAdd := append([]string{}, service.CapAdd...)
		for _, capability := range capAdd {
			if err := docker.ValidateCapAdd(capability); err != nil {
				return nil, skipped, warnings, fmt.Errorf("service %s: %w", service.Name, err)
			}
		}
		sourceType := db.SourceGit
		buildMode := db.BuildModeLocal
		imageRef := ""
		if strings.TrimSpace(service.Image) != "" && !service.Build {
			sourceType = db.SourceImage
			buildMode = db.BuildModeRemote
			imageRef = strings.TrimSpace(service.Image)
		}
		dockerfile := strings.TrimSpace(service.Dockerfile)
		if dockerfile == "" {
			dockerfile = "Dockerfile"
		}
		port := service.ContainerPort
		if port < 0 || port > 65535 {
			return nil, skipped, warnings, fmt.Errorf("service %s: invalid container port %d", service.Name, port)
		}
		draft := importApplyDraft{
			importApplyProject: importApplyProject{
				Name: service.Name, Slug: slug, Host: host,
				SourceType: sourceType, ImageRef: imageRef, BuildMode: buildMode,
				DockerfilePath: dockerfile, ContainerPort: port,
				CapAdd: capAdd, Volumes: volumes, EnvKeys: append([]string{}, service.EnvKeys...),
			},
			memoryMB: service.MemoryMB,
			cpus:     service.CPUs,
		}
		if len(service.Domains) > 1 {
			warnings = append(warnings, fmt.Sprintf("service %s: mapped primary domain %q; extra domains require manual routes", service.Name, host))
		}
		drafts = append(drafts, draft)
	}
	return drafts, skipped, warnings, nil
}

func importRouteHost(service importplan.Service, slug, domainSuffix string) string {
	best := ""
	for _, raw := range service.Domains {
		domain := strings.Trim(strings.ToLower(strings.TrimSpace(raw)), ".")
		if domain == "" {
			continue
		}
		if best == "" || len(domain) < len(best) || (len(domain) == len(best) && domain < best) {
			best = domain
		}
	}
	if best != "" {
		return best
	}
	if suffix := strings.Trim(strings.TrimSpace(domainSuffix), "."); suffix != "" {
		return slug + "." + suffix
	}
	return slug + ".localhost"
}

func importVolumeTargets(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		spec := strings.TrimSpace(entry)
		if spec == "" {
			continue
		}
		parts := strings.Split(spec, ":")
		target := parts[0]
		if len(parts) >= 3 {
			target = parts[1]
		} else if len(parts) == 2 {
			if strings.HasPrefix(strings.TrimSpace(parts[1]), "/") {
				target = parts[1]
			}
		}
		target = strings.TrimSpace(target)
		if !docker.ValidateVolumePath(target) {
			return nil, fmt.Errorf("invalid volume target %q from %q", target, entry)
		}
		if _, exists := seen[target]; exists {
			continue
		}
		seen[target] = struct{}{}
		out = append(out, target)
	}
	return out, nil
}

func importSlugify(s string) string {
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

func createImportProject(ctx context.Context, session *ephemeralAdminSession, draft importApplyDraft, serverID string) (importApplyProject, error) {
	payload := struct {
		Name           string   `json:"name"`
		Slug           string   `json:"slug"`
		Host           string   `json:"host"`
		ServerID       string   `json:"server_id"`
		SourceType     string   `json:"source_type"`
		ImageRef       string   `json:"image_ref,omitempty"`
		BuildMode      string   `json:"build_mode"`
		DockerfilePath string   `json:"dockerfile_path,omitempty"`
		ContainerPort  int      `json:"container_port,omitempty"`
		MemoryLimitMB  int64    `json:"memory_limit_mb,omitempty"`
		CPUCores       float64  `json:"cpu_cores,omitempty"`
		Volumes        []string `json:"volumes,omitempty"`
		CapAdd         []string `json:"cap_add,omitempty"`
	}{
		Name: draft.Name, Slug: draft.Slug, Host: draft.Host, ServerID: serverID,
		SourceType: draft.SourceType, ImageRef: draft.ImageRef, BuildMode: draft.BuildMode,
		DockerfilePath: draft.DockerfilePath, ContainerPort: draft.ContainerPort,
		MemoryLimitMB: draft.memoryMB, CPUCores: draft.cpus,
		Volumes: draft.Volumes, CapAdd: draft.CapAdd,
	}

	body, status, err := session.Do(ctx, http.MethodPost, "/api/projects", payload)
	if err != nil {
		return importApplyProject{}, err
	}
	if status != http.StatusCreated {
		return importApplyProject{}, daemonResponseError(body, status, "project create")
	}
	var response struct {
		Project struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			Slug       string `json:"slug"`
			ServerID   string `json:"server_id"`
			SourceType string `json:"source_type"`
			ImageRef   string `json:"image_ref"`
			Build      struct {
				Mode          string   `json:"mode"`
				ContainerPort int      `json:"container_port"`
				CapAdd        []string `json:"cap_add"`
				Volumes       []string `json:"volumes"`
			} `json:"build"`
		} `json:"project"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return importApplyProject{}, fmt.Errorf("decode daemon project response: %w", err)
	}
	if strings.TrimSpace(response.Project.ID) == "" {
		return importApplyProject{}, errors.New("daemon project response is missing the project id")
	}
	applied := draft.importApplyProject
	applied.ID = response.Project.ID
	if response.Project.Name != "" {
		applied.Name = response.Project.Name
	}
	if response.Project.Slug != "" {
		applied.Slug = response.Project.Slug
	}
	if response.Project.ServerID != "" {
		applied.ServerID = response.Project.ServerID
	} else {
		applied.ServerID = serverID
	}
	if response.Project.SourceType != "" {
		applied.SourceType = response.Project.SourceType
	}
	if response.Project.ImageRef != "" {
		applied.ImageRef = response.Project.ImageRef
	}
	if response.Project.Build.Mode != "" {
		applied.BuildMode = response.Project.Build.Mode
	}
	if response.Project.Build.ContainerPort > 0 {
		applied.ContainerPort = response.Project.Build.ContainerPort
	}
	if response.Project.Build.CapAdd != nil {
		applied.CapAdd = append([]string{}, response.Project.Build.CapAdd...)
	}
	if response.Project.Build.Volumes != nil {
		applied.Volumes = append([]string{}, response.Project.Build.Volumes...)
	}
	return applied, nil
}

func rollbackImportProjects(ctx context.Context, session *ephemeralAdminSession, created []importApplyProject) (map[string]bool, error) {
	var failures []string
	failedIDs := make(map[string]bool)
	for i := len(created) - 1; i >= 0; i-- {
		project := created[i]
		if strings.TrimSpace(project.ID) == "" {
			continue
		}
		body, status, err := session.Do(ctx, http.MethodDelete, "/api/projects/"+url.PathEscape(project.ID), nil)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", project.Slug, err))
			failedIDs[project.ID] = true
			continue
		}
		if status != http.StatusNoContent && status != http.StatusOK {
			failures = append(failures, fmt.Sprintf("%s: %v", project.Slug, daemonResponseError(body, status, "project delete")))
			failedIDs[project.ID] = true
		}
	}
	if len(failures) > 0 {
		return failedIDs, errors.New(strings.Join(failures, "; "))
	}
	return failedIDs, nil
}

func printImportApplySummary(summary importApplySummary) {
	fmt.Printf("%s import apply (%s): server %s\n", summary.Source, summary.Path, summary.Server)
	if summary.ServerID != "" {
		fmt.Printf("server_id: %s\n", summary.ServerID)
	}
	fmt.Printf("created %d project(s), skipped %d\n", len(summary.Projects), len(summary.Skipped))
	for _, project := range summary.Projects {
		fmt.Printf("\n  project %s (%s)\n", project.Name, project.Slug)
		if project.ID != "" {
			fmt.Printf("    id: %s\n", project.ID)
		}
		if project.Host != "" {
			fmt.Printf("    host: %s\n", project.Host)
		}
		if project.SourceType != "" {
			fmt.Printf("    source: %s\n", project.SourceType)
		}
		if project.ImageRef != "" {
			fmt.Printf("    image: %s\n", project.ImageRef)
		}
		if project.BuildMode != "" {
			fmt.Printf("    build_mode: %s\n", project.BuildMode)
		}
		if project.ContainerPort > 0 {
			fmt.Printf("    port: %d\n", project.ContainerPort)
		}
		if len(project.CapAdd) > 0 {
			fmt.Printf("    cap_add: %s\n", strings.Join(project.CapAdd, ", "))
		}
		if len(project.Volumes) > 0 {
			fmt.Printf("    volumes: %s\n", strings.Join(project.Volumes, ", "))
		}
		if len(project.EnvKeys) > 0 {
			fmt.Printf("    env keys: %s\n", strings.Join(project.EnvKeys, ", "))
		}
	}
	if len(summary.Skipped) > 0 {
		sort.Strings(summary.Skipped)
		fmt.Printf("\n  skipped: %s\n", strings.Join(summary.Skipped, ", "))
	}
	if len(summary.Errors) > 0 {
		fmt.Println("\n  errors:")
		for _, item := range summary.Errors {
			fmt.Printf("    error: %s\n", item)
		}
	}
	if len(summary.Warnings) > 0 {
		fmt.Println("\n  warnings:")
		for _, item := range summary.Warnings {
			fmt.Printf("    warning: %s\n", item)
		}
	}
}
