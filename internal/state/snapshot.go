// Package state mirrors non-secret topology to TOML and restores it into
// SQLite. Secret values are never written to the TOML document; an optional
// AES-GCM encrypted bundle carries them separately.
package state

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/varadaraj772/drydock/internal/db"
)

// FormatVersion is the TOML schema version.
const FormatVersion = 1

// Snapshot is the complete non-secret topology of an instance.
type Snapshot struct {
	FormatVersion int       `toml:"format_version"`
	Projects      []Project `toml:"projects"`
}

// Project is one topology entry.
type Project struct {
	ID             string `toml:"id"`
	Name           string `toml:"name"`
	Slug           string `toml:"slug"`
	RepoURL        string `toml:"repo_url"`
	RepoFullName   string `toml:"repo_full_name,omitempty"`
	Branch         string `toml:"branch"`
	InstallationID *int64 `toml:"installation_id,omitempty"`
	AutoDeploy     *bool  `toml:"auto_deploy,omitempty"`
	WebhookBranch  string `toml:"webhook_branch,omitempty"`
	SourceType     string `toml:"source_type,omitempty"`
	ImageRef       string `toml:"image_ref,omitempty"`
	Build          Build  `toml:"build"`
	Route          *Route `toml:"route,omitempty"`
	Env            []Env  `toml:"env,omitempty"`
}

// Build holds non-secret build and runtime overrides.
type Build struct {
	Mode               string   `toml:"mode"`
	DockerfilePath     string   `toml:"dockerfile_path"`
	InstallCmd         string   `toml:"install_cmd"`
	BuildCmd           string   `toml:"build_cmd"`
	StartCmd           string   `toml:"start_cmd"`
	OutputDir          string   `toml:"output_dir"`
	HealthPath         string   `toml:"health_path"`
	ContainerPort      int      `toml:"container_port"`
	MemoryBytes        int64    `toml:"memory_bytes,omitempty"`
	NanoCPUs           int64    `toml:"nano_cpus,omitempty"`
	MemoryLimitMB      int64    `toml:"memory_limit_mb,omitempty"`
	CPUCores           float64  `toml:"cpu_cores,omitempty"`
	PidsLimit          int64    `toml:"pids_limit,omitempty"`
	BuildMemoryLimitMB int64    `toml:"build_memory_limit_mb,omitempty"`
	CapAdd             []string `toml:"cap_add,omitempty"`
}

// Route is the public hostname binding.
type Route struct {
	Host string `toml:"host"`
}

// Env is a key name only. Values live in the encrypted bundle.
type Env struct {
	Key       string `toml:"key"`
	BuildTime bool   `toml:"build_time"`
}

// BuildSnapshot reads current topology from SQLite.
func BuildSnapshot(ctx context.Context, database *db.DB) (Snapshot, error) {
	if database == nil {
		return Snapshot{}, errors.New("state: database is required")
	}
	projects, err := database.ListProjects(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	out := Snapshot{FormatVersion: FormatVersion, Projects: make([]Project, 0, len(projects))}
	for _, p := range projects {
		cfg, err := database.GetBuildConfig(ctx, p.ID)
		if err != nil {
			return Snapshot{}, fmt.Errorf("state: build config for %s: %w", p.Slug, err)
		}
		autoDeploy := p.AutoDeploy
		sourceType := p.SourceType
		if sourceType == db.SourceGit {
			sourceType = ""
		}
		entry := Project{
			ID:             p.ID,
			Name:           p.Name,
			Slug:           p.Slug,
			RepoURL:        sanitizeRepoURL(p.RepoURL),
			RepoFullName:   p.RepoFullName,
			Branch:         p.Branch,
			InstallationID: p.InstallationID,
			AutoDeploy:     &autoDeploy,
			WebhookBranch:  p.WebhookBranch,
			SourceType:     sourceType,
			ImageRef:       p.ImageRef,
			Build: Build{
				Mode:               cfg.BuildMode,
				DockerfilePath:     cfg.DockerfilePath,
				InstallCmd:         cfg.InstallCmd,
				BuildCmd:           cfg.BuildCmd,
				StartCmd:           cfg.StartCmd,
				OutputDir:          cfg.OutputDir,
				HealthPath:         cfg.HealthPath,
				ContainerPort:      cfg.ContainerPort,
				MemoryBytes:        cfg.MemoryBytes,
				NanoCPUs:           cfg.NanoCPUs,
				MemoryLimitMB:      cfg.MemoryLimitMB,
				CPUCores:           cfg.CPUCores,
				PidsLimit:          cfg.PidsLimit,
				BuildMemoryLimitMB: cfg.BuildMemoryLimitMB,
				CapAdd:             append([]string{}, cfg.CapAdd...),
			},
		}
		if route, err := database.GetRoute(ctx, p.ID); err == nil {
			entry.Route = &Route{Host: route.Host}
		} else if !errors.Is(err, db.ErrNotFound) {
			return Snapshot{}, fmt.Errorf("state: route for %s: %w", p.Slug, err)
		}
		vars, err := database.ListEnvKeys(ctx, p.ID)
		if err != nil {
			return Snapshot{}, fmt.Errorf("state: env for %s: %w", p.Slug, err)
		}
		for _, v := range vars {
			entry.Env = append(entry.Env, Env{Key: v.Key, BuildTime: v.IsBuildTime})
		}
		out.Projects = append(out.Projects, entry)
	}
	normalize(&out)
	return out, nil
}

// Encode serialises a snapshot deterministically.
func Encode(s Snapshot) ([]byte, error) {
	s = cloneSnapshot(s)
	s.FormatVersion = FormatVersion
	normalize(&s)
	if err := validate(s); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(s); err != nil {
		return nil, fmt.Errorf("state: encode toml: %w", err)
	}
	return buf.Bytes(), nil
}

func cloneSnapshot(s Snapshot) Snapshot {
	s.Projects = append([]Project(nil), s.Projects...)
	for i := range s.Projects {
		s.Projects[i].Env = append([]Env(nil), s.Projects[i].Env...)
		if s.Projects[i].Route != nil {
			route := *s.Projects[i].Route
			s.Projects[i].Route = &route
		}
		if s.Projects[i].InstallationID != nil {
			id := *s.Projects[i].InstallationID
			s.Projects[i].InstallationID = &id
		}
		if s.Projects[i].AutoDeploy != nil {
			auto := *s.Projects[i].AutoDeploy
			s.Projects[i].AutoDeploy = &auto
		}
	}
	return s
}

// Decode parses and validates a snapshot, rejecting unknown fields.
func Decode(data []byte) (Snapshot, error) {
	var s Snapshot
	meta, err := toml.Decode(string(data), &s)
	if err != nil {
		return Snapshot{}, fmt.Errorf("state: decode toml: %w", err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, key := range undecoded {
			keys = append(keys, key.String())
		}
		return Snapshot{}, fmt.Errorf("state: unknown toml keys: %s", strings.Join(keys, ", "))
	}
	if s.FormatVersion != FormatVersion {
		return Snapshot{}, fmt.Errorf("state: unsupported format_version %d", s.FormatVersion)
	}
	normalize(&s)
	if err := validate(s); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

// WriteFile atomically writes a snapshot with 0600 permissions.
func WriteFile(path string, s Snapshot) error {
	data, err := Encode(s)
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

// ReadFile loads a snapshot from disk.
func ReadFile(path string) (Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, err
	}
	return Decode(data)
}

// Mirror keeps the declarative TOML in sync with SQLite.
type Mirror struct {
	DB     *db.DB
	Path   string
	Logger *slog.Logger
}

// NewMirror builds a mirror.
func NewMirror(database *db.DB, path string) *Mirror {
	return &Mirror{DB: database, Path: path, Logger: slog.Default()}
}

// Sync writes the current topology. An empty path is a no-op.
func (m *Mirror) Sync(ctx context.Context) error {
	if m.Path == "" {
		return nil
	}
	snapshot, err := BuildSnapshot(ctx, m.DB)
	if err != nil {
		return err
	}
	if err := WriteFile(m.Path, snapshot); err != nil {
		return err
	}
	return nil
}

// OnMutate is a db.MutationHook that refreshes the mirror.
func (m *Mirror) OnMutate(ctx context.Context) {
	logger := m.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if err := m.Sync(ctx); err != nil {
		logger.Warn("state mirror failed", "path", m.Path, "err", err)
	}
}

// Report summarises a restore.
type Report struct {
	Projects int
	Builds   int
	Routes   int
	EnvKeys  int
	IDMap    map[string]string
}

// Restorer reconciles a snapshot into SQLite.
type Restorer struct {
	DB     *db.DB
	Logger *slog.Logger
}

// NewRestorer builds a restorer.
func NewRestorer(database *db.DB) *Restorer {
	return &Restorer{DB: database, Logger: slog.Default()}
}

// Restore upserts every project, build config, route and env key metadata.
// Env values are applied separately from an encrypted bundle.
func (r *Restorer) Restore(ctx context.Context, s Snapshot) (Report, error) {
	if r.DB == nil {
		return Report{}, errors.New("state: database is required")
	}
	if s.FormatVersion == 0 {
		s.FormatVersion = FormatVersion
	}
	if s.FormatVersion != FormatVersion {
		return Report{}, fmt.Errorf("state: unsupported format_version %d", s.FormatVersion)
	}
	s = cloneSnapshot(s)
	normalize(&s)
	if err := validate(s); err != nil {
		return Report{}, err
	}

	report := Report{IDMap: make(map[string]string, len(s.Projects))}
	var errs []error
	for _, p := range s.Projects {
		autoDeploy := true
		if p.AutoDeploy != nil {
			autoDeploy = *p.AutoDeploy
		}
		project, err := r.DB.RestoreProject(ctx, db.Project{
			ID:             p.ID,
			Name:           p.Name,
			Slug:           p.Slug,
			RepoURL:        p.RepoURL,
			RepoFullName:   p.RepoFullName,
			Branch:         p.Branch,
			InstallationID: p.InstallationID,
			AutoDeploy:     autoDeploy,
			WebhookBranch:  p.WebhookBranch,
			SourceType:     p.SourceType,
			ImageRef:       p.ImageRef,
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("restore project %s: %w", p.Slug, err))
			continue
		}
		report.Projects++
		report.IDMap[p.ID] = project.ID

		if err := r.DB.SaveBuildConfig(ctx, db.BuildConfig{
			ProjectID:          project.ID,
			BuildMode:          p.Build.Mode,
			DockerfilePath:     p.Build.DockerfilePath,
			InstallCmd:         p.Build.InstallCmd,
			BuildCmd:           p.Build.BuildCmd,
			StartCmd:           p.Build.StartCmd,
			OutputDir:          p.Build.OutputDir,
			HealthPath:         p.Build.HealthPath,
			ContainerPort:      p.Build.ContainerPort,
			MemoryBytes:        p.Build.MemoryBytes,
			NanoCPUs:           p.Build.NanoCPUs,
			MemoryLimitMB:      p.Build.MemoryLimitMB,
			CPUCores:           p.Build.CPUCores,
			PidsLimit:          p.Build.PidsLimit,
			BuildMemoryLimitMB: p.Build.BuildMemoryLimitMB,
			CapAdd:             append([]string(nil), p.Build.CapAdd...),
		}); err != nil {
			errs = append(errs, fmt.Errorf("restore build %s: %w", p.Slug, err))
			continue
		}
		report.Builds++

		if p.Route != nil {
			if err := r.DB.UpsertRoute(ctx, project.ID, p.Route.Host, "drydock_route_"+project.ID); err != nil {
				errs = append(errs, fmt.Errorf("restore route %s: %w", p.Slug, err))
			} else {
				report.Routes++
			}
		}
		for _, e := range p.Env {
			if err := r.DB.RestoreEnvKey(ctx, project.ID, e.Key, e.BuildTime); err != nil {
				errs = append(errs, fmt.Errorf("restore env key %s/%s: %w", p.Slug, e.Key, err))
				continue
			}
			report.EnvKeys++
		}
	}
	return report, errors.Join(errs...)
}

func normalize(s *Snapshot) {
	if s.FormatVersion == 0 {
		s.FormatVersion = FormatVersion
	}
	if s.Projects == nil {
		s.Projects = []Project{}
	}
	sort.Slice(s.Projects, func(i, j int) bool {
		if s.Projects[i].Slug == s.Projects[j].Slug {
			return s.Projects[i].ID < s.Projects[j].ID
		}
		return s.Projects[i].Slug < s.Projects[j].Slug
	})
	for i := range s.Projects {
		sort.Slice(s.Projects[i].Env, func(a, b int) bool {
			return s.Projects[i].Env[a].Key < s.Projects[i].Env[b].Key
		})
	}
}

func validate(s Snapshot) error {
	slugs := make(map[string]struct{}, len(s.Projects))
	ids := make(map[string]struct{}, len(s.Projects))
	for _, p := range s.Projects {
		if p.Name == "" || p.Slug == "" {
			return errors.New("state: every project needs a name and slug")
		}
		if !safeID(p.ID) {
			return fmt.Errorf("state: invalid project id %q", p.ID)
		}
		if _, ok := slugs[p.Slug]; ok {
			return fmt.Errorf("state: duplicate project slug %q", p.Slug)
		}
		if _, ok := ids[p.ID]; ok {
			return fmt.Errorf("state: duplicate project id %q", p.ID)
		}
		slugs[p.Slug] = struct{}{}
		ids[p.ID] = struct{}{}
		if p.Route != nil && strings.TrimSpace(p.Route.Host) == "" {
			return fmt.Errorf("state: project %s has an empty route host", p.Slug)
		}
		if p.Build.ContainerPort < 0 || p.Build.ContainerPort > 65535 {
			return fmt.Errorf("state: project %s has an invalid container port", p.Slug)
		}
		if p.Build.MemoryBytes < 0 || p.Build.NanoCPUs < 0 ||
			p.Build.MemoryLimitMB < 0 || p.Build.CPUCores < 0 || p.Build.PidsLimit < 0 ||
			p.Build.BuildMemoryLimitMB < 0 {
			return fmt.Errorf("state: project %s has negative resource limits", p.Slug)
		}
		if p.InstallationID != nil && *p.InstallationID < 0 {
			return fmt.Errorf("state: project %s has a negative installation id", p.Slug)
		}
		if p.SourceType != "" && p.SourceType != db.SourceGit && p.SourceType != db.SourceImage {
			return fmt.Errorf("state: project %s has an invalid source type", p.Slug)
		}
		if p.SourceType == db.SourceImage && strings.TrimSpace(p.ImageRef) == "" {
			return fmt.Errorf("state: image project %s has no image reference", p.Slug)
		}
		seen := make(map[string]struct{}, len(p.Env))
		for _, e := range p.Env {
			if e.Key == "" {
				return fmt.Errorf("state: project %s has an empty env key", p.Slug)
			}
			if _, ok := seen[e.Key]; ok {
				return fmt.Errorf("state: project %s has duplicate env key %q", p.Slug, e.Key)
			}
			seen[e.Key] = struct{}{}
		}
	}
	return nil
}

func safeID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("state: create directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".drydock-*")
	if err != nil {
		return fmt.Errorf("state: create temp: %w", err)
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("state: write: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("state: sync: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("state: close: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("state: rename: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// WriteAtomic exposes the safe writer for the encrypted bundle.
func WriteAtomic(path string, data []byte) error {
	return writeAtomic(path, data)
}
