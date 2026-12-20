package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// CreateProject inserts a project and its default build configuration in one
// transaction. Name and slug must be unique.
func (d *DB) CreateProject(ctx context.Context, name, slug, repoURL, branch, ownerID string) (*Project, error) {
	name = strings.TrimSpace(name)
	slug = strings.TrimSpace(slug)
	if name == "" || slug == "" {
		return nil, errors.New("db: project name and slug are required")
	}
	if branch == "" {
		branch = "main"
	}
	now := Now()
	p := &Project{
		ID:         NewID("prj"),
		Name:       name,
		Slug:       slug,
		RepoURL:    repoURL,
		Branch:     branch,
		OwnerID:    ownerID,
		AutoDeploy: true,
		SourceType: SourceGit,
		ServerID:   ServerModeLocal,
		CreatedAt:  parseOrZero(now),
		UpdatedAt:  parseOrZero(now),
	}
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("db: begin create project: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `INSERT INTO projects
		(id, name, slug, repo_url, repo_full_name, branch, repo_dir, owner_id, installation_id,
		 auto_deploy, source_type, image_ref, registry_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, NULL, 1, ?, '', NULL, ?, ?)`,
		p.ID, p.Name, p.Slug, p.RepoURL, p.RepoFullName, p.Branch, nullableString(p.OwnerID),
		SourceGit, now, now); err != nil {
		return nil, fmt.Errorf("db: insert project: %w", err)
	}
	if p.OwnerID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_members
			(project_id, user_id, role, created_at) VALUES (?, ?, 'owner', ?)`,
			p.ID, p.OwnerID, now); err != nil {
			return nil, fmt.Errorf("db: insert project owner: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_build_configs
		(project_id, updated_at) VALUES (?, ?)`, p.ID, now); err != nil {
		return nil, fmt.Errorf("db: insert build config: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("db: commit create project: %w", err)
	}
	d.notify(ctx)
	return p, nil
}

const projectColumns = `id, name, slug, repo_url, repo_full_name, branch, repo_dir,
	COALESCE(owner_id, ''), COALESCE(installation_id, 0), auto_deploy,
	COALESCE(webhook_branch, ''), webhook_secret_enc,
	source_type, image_ref, COALESCE(registry_id, ''),
	previous_healthy_image_ref, previous_healthy_image_id, previous_healthy_commit_sha,
	previous_healthy_config, COALESCE(NULLIF(server_id, ''), 'local'),
	template_initial_pending, created_at, updated_at`

// GetProject returns a project by ID.
func (d *DB) GetProject(ctx context.Context, id string) (*Project, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = ?`, id)
	return scanProject(row)
}

// GetProjectBySlug returns a project by slug.
func (d *DB) GetProjectBySlug(ctx context.Context, slug string) (*Project, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE slug = ?`, slug)
	return scanProject(row)
}

// ListProjects returns projects newest first.
func (d *DB) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("db: list projects: %w", err)
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// UpdateProject persists editable project metadata.
func (d *DB) UpdateProject(ctx context.Context, p *Project) error {
	if p == nil || p.ID == "" {
		return errors.New("db: project id is required")
	}
	now := Now()
	if p.SourceType == "" {
		p.SourceType = SourceGit
	}
	if strings.TrimSpace(p.ServerID) == "" {
		p.ServerID = ServerModeLocal
	}
	res, err := d.writer.ExecContext(ctx, `UPDATE projects SET
		name = ?, slug = ?, repo_url = ?, repo_full_name = ?, branch = ?,
		installation_id = ?, auto_deploy = ?, webhook_branch = ?, webhook_secret_enc = ?,
		source_type = ?, image_ref = ?, registry_id = ?, server_id = ?, updated_at = ? WHERE id = ?`,
		p.Name, p.Slug, p.RepoURL, p.RepoFullName, p.Branch,
		nullableInt64(p.InstallationID), boolInt(p.AutoDeploy), p.WebhookBranch,
		nullableBytes(p.WebhookSecretEnc), p.SourceType, p.ImageRef,
		nullableString(p.RegistryID), p.ServerID, now, p.ID)
	if err != nil {
		return fmt.Errorf("db: update project: %w", err)
	}
	if err := requireAffected(res, "project", p.ID); err != nil {
		return err
	}
	p.UpdatedAt = parseOrZero(now)
	d.notify(ctx)
	return nil
}

// SetProjectRepo updates the repository pointer and branch.
func (d *DB) SetProjectRepo(ctx context.Context, id, repoURL, branch string) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE projects SET repo_url = ?, branch = ?, updated_at = ? WHERE id = ?`,
		repoURL, branch, Now(), id)
	if err != nil {
		return fmt.Errorf("db: update project repo: %w", err)
	}
	if err := requireAffected(res, "project", id); err != nil {
		return err
	}
	d.notify(ctx)
	return nil
}

// SetProjectPreviousHealthy records the last stable rollback checkpoint.
func (d *DB) SetProjectPreviousHealthy(ctx context.Context, projectID, imageRef, imageID, commit, configJSON string) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE projects SET
		previous_healthy_image_ref = ?, previous_healthy_image_id = ?,
		previous_healthy_commit_sha = ?, previous_healthy_config = ?, updated_at = ?
		WHERE id = ?`, imageRef, imageID, commit, configJSON, Now(), projectID)
	if err != nil {
		return fmt.Errorf("db: set previous healthy image: %w", err)
	}
	return requireAffected(res, "project", projectID)
}

// SetProjectTemplateInitialPending marks whether a template-created project is
// still waiting for its first successful deployment.
func (d *DB) SetProjectTemplateInitialPending(ctx context.Context, projectID string, pending bool) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE projects SET
		template_initial_pending = ?, updated_at = ? WHERE id = ?`,
		boolInt(pending), Now(), projectID)
	if err != nil {
		return fmt.Errorf("db: set template initial pending: %w", err)
	}
	if err := requireAffected(res, "project", projectID); err != nil {
		return err
	}
	d.notify(ctx)
	return nil
}

// DeleteProject removes a project and cascades to owned rows.
func (d *DB) DeleteProject(ctx context.Context, id string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete project: %w", err)
	}
	if err := requireAffected(res, "project", id); err != nil {
		return err
	}
	d.notify(ctx)
	return nil
}

// GetBuildConfig returns build settings for a project.
func (d *DB) GetBuildConfig(ctx context.Context, projectID string) (*BuildConfig, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT project_id, build_mode, dockerfile_path,
		install_cmd, build_cmd, start_cmd, output_dir, health_path, container_port,
		memory_bytes, nano_cpus, memory_limit_mb, cpu_cores, pids_limit,
		build_memory_limit_mb, volumes_json, cap_add_json, updated_at
		FROM project_build_configs WHERE project_id = ?`, projectID)
	var b BuildConfig
	var updated, volumesJSON, capAddJSON string
	err := row.Scan(&b.ProjectID, &b.BuildMode, &b.DockerfilePath, &b.InstallCmd, &b.BuildCmd,
		&b.StartCmd, &b.OutputDir, &b.HealthPath, &b.ContainerPort, &b.MemoryBytes, &b.NanoCPUs,
		&b.MemoryLimitMB, &b.CPUCores, &b.PidsLimit, &b.BuildMemoryLimitMB, &volumesJSON, &capAddJSON, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: build config %s", ErrNotFound, projectID)
	}
	if err != nil {
		return nil, fmt.Errorf("db: get build config: %w", err)
	}
	normalizeBuildConfig(&b)
	b.Volumes = decodeStringList(volumesJSON)
	b.CapAdd = decodeStringList(capAddJSON)
	b.UpdatedAt = parseOrZero(updated)
	return &b, nil
}

func decodeStringList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil || values == nil {
		return []string{}
	}
	return values
}

func normalizeBuildConfig(b *BuildConfig) {
	if b.MemoryLimitMB <= 0 && b.MemoryBytes > 0 {
		b.MemoryLimitMB = b.MemoryBytes / (1 << 20)
	}
	if b.MemoryBytes <= 0 && b.MemoryLimitMB > 0 {
		b.MemoryBytes = b.MemoryLimitMB << 20
	}
	if b.CPUCores <= 0 && b.NanoCPUs > 0 {
		b.CPUCores = float64(b.NanoCPUs) / 1_000_000_000
	}
	if b.NanoCPUs <= 0 && b.CPUCores > 0 {
		b.NanoCPUs = int64(math.Round(b.CPUCores * 1_000_000_000))
	}
}

// SaveBuildConfig upserts build settings.
func (d *DB) SaveBuildConfig(ctx context.Context, b BuildConfig) error {
	if b.BuildMode == "" {
		b.BuildMode = BuildModeRemote
	}
	if b.DockerfilePath == "" {
		b.DockerfilePath = "Dockerfile"
	}
	if b.HealthPath == "" {
		b.HealthPath = "/"
	}
	if b.ContainerPort == 0 {
		b.ContainerPort = 3000
	}
	if b.MemoryBytes > 0 && b.MemoryLimitMB > 0 && b.MemoryBytes != b.MemoryLimitMB<<20 {
		// Legacy callers update memory_bytes directly. Keep it authoritative
		// when the two representations disagree.
		b.MemoryLimitMB = b.MemoryBytes / (1 << 20)
	} else if b.MemoryLimitMB <= 0 && b.MemoryBytes > 0 {
		b.MemoryLimitMB = b.MemoryBytes / (1 << 20)
	}
	if b.MemoryLimitMB <= 0 {
		b.MemoryLimitMB = 512
	}
	b.MemoryBytes = b.MemoryLimitMB << 20
	nanoFromCores := int64(math.Round(b.CPUCores * 1_000_000_000))
	if b.NanoCPUs > 0 && b.CPUCores > 0 && b.NanoCPUs != nanoFromCores {
		b.CPUCores = float64(b.NanoCPUs) / 1_000_000_000
	} else if b.CPUCores <= 0 && b.NanoCPUs > 0 {
		b.CPUCores = float64(b.NanoCPUs) / 1_000_000_000
	}
	if b.CPUCores <= 0 {
		b.CPUCores = 1
	}
	b.NanoCPUs = int64(math.Round(b.CPUCores * 1_000_000_000))
	if b.Volumes == nil {
		b.Volumes = []string{}
	}
	if b.CapAdd == nil {
		b.CapAdd = []string{}
	}
	volumesJSON, err := json.Marshal(b.Volumes)
	if err != nil {
		return fmt.Errorf("db: encode build volumes: %w", err)
	}
	capAddJSON, err := json.Marshal(b.CapAdd)
	if err != nil {
		return fmt.Errorf("db: encode build cap_add: %w", err)
	}
	_, err = d.writer.ExecContext(ctx, `INSERT INTO project_build_configs
		(project_id, build_mode, dockerfile_path, install_cmd, build_cmd, start_cmd,
		 output_dir, health_path, container_port, memory_bytes, nano_cpus,
		 memory_limit_mb, cpu_cores, pids_limit, build_memory_limit_mb,
		 volumes_json, cap_add_json, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET
		 build_mode=excluded.build_mode, dockerfile_path=excluded.dockerfile_path,
		 install_cmd=excluded.install_cmd, build_cmd=excluded.build_cmd,
		 start_cmd=excluded.start_cmd, output_dir=excluded.output_dir,
		 health_path=excluded.health_path, container_port=excluded.container_port,
		 memory_bytes=excluded.memory_bytes, nano_cpus=excluded.nano_cpus,
		 memory_limit_mb=excluded.memory_limit_mb, cpu_cores=excluded.cpu_cores,
		 pids_limit=excluded.pids_limit, build_memory_limit_mb=excluded.build_memory_limit_mb,
		 volumes_json=excluded.volumes_json, cap_add_json=excluded.cap_add_json,
		 updated_at=excluded.updated_at`,
		b.ProjectID, b.BuildMode, b.DockerfilePath, b.InstallCmd, b.BuildCmd, b.StartCmd,
		b.OutputDir, b.HealthPath, b.ContainerPort, b.MemoryBytes, b.NanoCPUs,
		b.MemoryLimitMB, b.CPUCores, b.PidsLimit, b.BuildMemoryLimitMB,
		string(volumesJSON), string(capAddJSON), Now())
	if err != nil {
		return fmt.Errorf("db: save build config: %w", err)
	}
	d.notify(ctx)
	return nil
}

// PutEnvVar upserts an encrypted environment variable. The caller supplies an
// already sealed value; db never sees plaintext.
func (d *DB) PutEnvVar(ctx context.Context, projectID, key string, sealed []byte, buildTime bool) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("db: env var key is required")
	}
	if len(sealed) == 0 {
		return errors.New("db: env var ciphertext is empty")
	}
	now := Now()
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: begin put env var: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_vars
		(id, project_id, key, value_enc, is_build_time, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, key) DO UPDATE SET
		 value_enc=excluded.value_enc, is_build_time=excluded.is_build_time,
		 updated_at=excluded.updated_at`,
		NewID("env"), projectID, key, sealed, boolInt(buildTime), now, now); err != nil {
		return fmt.Errorf("db: put env var: %w", err)
	}
	if err := upsertEnvKey(ctx, tx, projectID, key, buildTime, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit env var: %w", err)
	}
	d.notify(ctx)
	return nil
}

func upsertEnvKey(ctx context.Context, tx *sql.Tx, projectID, key string, buildTime bool, now string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_key_metadata
		(project_id, key, is_build_time, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id, key) DO UPDATE SET
		 is_build_time=excluded.is_build_time, updated_at=excluded.updated_at`,
		projectID, key, boolInt(buildTime), now, now); err != nil {
		return fmt.Errorf("db: put env key metadata: %w", err)
	}
	return nil
}

// RestoreEnvKey records non-secret env metadata without a value.
func (d *DB) RestoreEnvKey(ctx context.Context, projectID, key string, buildTime bool) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("db: env var key is required")
	}
	now := Now()
	_, err := d.writer.ExecContext(ctx, `INSERT INTO env_key_metadata
		(project_id, key, is_build_time, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id, key) DO UPDATE SET
		 is_build_time=excluded.is_build_time, updated_at=excluded.updated_at`,
		projectID, key, boolInt(buildTime), now, now)
	if err != nil {
		return fmt.Errorf("db: restore env key: %w", err)
	}
	d.notify(ctx)
	return nil
}

// ListEnvKeys returns env metadata even when values have not been restored yet.
func (d *DB) ListEnvKeys(ctx context.Context, projectID string) ([]EnvKey, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT key, MAX(is_build_time) FROM (
			SELECT key, is_build_time FROM env_vars WHERE project_id = ?
			UNION ALL
			SELECT key, is_build_time FROM env_key_metadata WHERE project_id = ?
		) GROUP BY key ORDER BY key`, projectID, projectID)
	if err != nil {
		return nil, fmt.Errorf("db: list env keys: %w", err)
	}
	defer rows.Close()
	var out []EnvKey
	for rows.Next() {
		var key string
		var buildTime int
		if err := rows.Scan(&key, &buildTime); err != nil {
			return nil, fmt.Errorf("db: scan env key: %w", err)
		}
		out = append(out, EnvKey{Key: key, IsBuildTime: buildTime != 0})
	}
	return out, rows.Err()
}

// ListEnvVars returns sealed env vars for a project.
func (d *DB) ListEnvVars(ctx context.Context, projectID string) ([]EnvVar, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT id, project_id, key, value_enc,
		is_build_time, created_at, updated_at FROM env_vars WHERE project_id = ? ORDER BY key`, projectID)
	if err != nil {
		return nil, fmt.Errorf("db: list env vars: %w", err)
	}
	defer rows.Close()
	var out []EnvVar
	for rows.Next() {
		var e EnvVar
		var buildTime int
		var created, updated string
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.Key, &e.ValueEnc, &buildTime, &created, &updated); err != nil {
			return nil, fmt.Errorf("db: scan env var: %w", err)
		}
		e.IsBuildTime = buildTime != 0
		e.CreatedAt = parseOrZero(created)
		e.UpdatedAt = parseOrZero(updated)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteEnvVar removes a variable by key, including metadata-only keys.
func (d *DB) DeleteEnvVar(ctx context.Context, projectID, key string) error {
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: begin delete env var: %w", err)
	}
	defer tx.Rollback()
	res1, err := tx.ExecContext(ctx, `DELETE FROM env_vars WHERE project_id = ? AND key = ?`, projectID, key)
	if err != nil {
		return fmt.Errorf("db: delete env var: %w", err)
	}
	res2, err := tx.ExecContext(ctx, `DELETE FROM env_key_metadata WHERE project_id = ? AND key = ?`, projectID, key)
	if err != nil {
		return fmt.Errorf("db: delete env key metadata: %w", err)
	}
	n1, _ := res1.RowsAffected()
	n2, _ := res2.RowsAffected()
	if n1+n2 == 0 {
		return fmt.Errorf("%w: env var %s", ErrNotFound, key)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit delete env var: %w", err)
	}
	d.notify(ctx)
	return nil
}

func scanProject(row interface{ Scan(...any) error }) (*Project, error) {
	var p Project
	var installationID int64
	var autoDeploy int
	var templatePending int
	var created, updated string
	err := row.Scan(&p.ID, &p.Name, &p.Slug, &p.RepoURL, &p.RepoFullName, &p.Branch, &p.RepoDir,
		&p.OwnerID, &installationID, &autoDeploy,
		&p.WebhookBranch, &p.WebhookSecretEnc,
		&p.SourceType, &p.ImageRef, &p.RegistryID,
		&p.PreviousHealthyImageRef, &p.PreviousHealthyImageID, &p.PreviousHealthyCommit,
		&p.PreviousHealthyConfig, &p.ServerID, &templatePending, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: project", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan project: %w", err)
	}
	if installationID != 0 {
		id := installationID
		p.InstallationID = &id
	}
	p.AutoDeploy = autoDeploy != 0
	p.TemplateInitialPending = templatePending != 0
	p.CreatedAt = parseOrZero(created)
	p.UpdatedAt = parseOrZero(updated)
	return &p, nil
}

func requireAffected(res sql.Result, kind, id string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("db: affected rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s %s", ErrNotFound, kind, id)
	}
	return nil
}

func nullableInt64(v *int64) any {
	if v == nil || *v == 0 {
		return nil
	}
	return *v
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func parseOrZero(s string) (t time.Time) {
	t, _ = ParseTime(s)
	return t
}
