package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const deploymentColumns = `id, project_id, status, commit_sha, image_ref, image_id,
	container_id, host_port, COALESCE(previous_deployment_id, ''), error,
	failure_reason, failure_exit_code, failure_oom_killed, created_at, updated_at`

// CreateDeployment inserts a deployment in QUEUED when no status is set.
func (d *DB) CreateDeployment(ctx context.Context, dep *Deployment) error {
	if dep == nil {
		return errors.New("db: deployment is nil")
	}
	if dep.ProjectID == "" {
		return errors.New("db: deployment project id is required")
	}
	if dep.ID == "" {
		dep.ID = NewID("dep")
	}
	if dep.Status == "" {
		dep.Status = DeployQueued
	}
	now := Now()
	if dep.CreatedAt.IsZero() {
		dep.CreatedAt = parseOrZero(now)
	}
	dep.UpdatedAt = parseOrZero(now)
	_, err := d.writer.ExecContext(ctx, `INSERT INTO deployments
		(id, project_id, status, commit_sha, image_ref, image_id, container_id, host_port,
		 previous_deployment_id, error, failure_reason, failure_exit_code,
		 failure_oom_killed, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		dep.ID, dep.ProjectID, dep.Status, dep.CommitSHA, dep.ImageRef, dep.ImageID,
		dep.ContainerID, dep.HostPort, nullableString(dep.PreviousDeploymentID), dep.Error,
		dep.FailureReason, dep.FailureExitCode, boolInt(dep.FailureOOMKilled), now, now)
	if err != nil {
		return fmt.Errorf("db: create deployment: %w", err)
	}
	return nil
}

// GetDeployment returns a deployment by ID.
func (d *DB) GetDeployment(ctx context.Context, id string) (*Deployment, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+deploymentColumns+` FROM deployments WHERE id = ?`, id)
	return scanDeployment(row)
}

// UpdateDeployment persists mutable deployment fields.
func (d *DB) UpdateDeployment(ctx context.Context, dep *Deployment) error {
	if dep == nil || dep.ID == "" {
		return errors.New("db: deployment id is required")
	}
	dep.UpdatedAt = parseOrZero(Now())
	res, err := d.writer.ExecContext(ctx, `UPDATE deployments SET
		status = ?, commit_sha = ?, image_ref = ?, image_id = ?, container_id = ?,
		host_port = ?, previous_deployment_id = ?, error = ?, failure_reason = ?,
		failure_exit_code = ?, failure_oom_killed = ?, updated_at = ?
		WHERE id = ?`,
		dep.Status, dep.CommitSHA, dep.ImageRef, dep.ImageID, dep.ContainerID,
		dep.HostPort, nullableString(dep.PreviousDeploymentID), dep.Error,
		dep.FailureReason, dep.FailureExitCode, boolInt(dep.FailureOOMKilled), Now(), dep.ID)
	if err != nil {
		return fmt.Errorf("db: update deployment: %w", err)
	}
	return requireAffected(res, "deployment", dep.ID)
}

// SetDeploymentStatus updates the state label and error text.
func (d *DB) SetDeploymentStatus(ctx context.Context, id, status, errMsg string) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE deployments SET status = ?, error = ?, updated_at = ? WHERE id = ?`,
		status, errMsg, Now(), id)
	if err != nil {
		return fmt.Errorf("db: set deployment status: %w", err)
	}
	return requireAffected(res, "deployment", id)
}

// SetDeploymentRuntime records the candidate container and its loopback port.
func (d *DB) SetDeploymentRuntime(ctx context.Context, id, imageRef, imageID, containerID string, hostPort int) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE deployments SET
		image_ref = ?, image_id = ?, container_id = ?, host_port = ?, updated_at = ?
		WHERE id = ?`, imageRef, imageID, containerID, hostPort, Now(), id)
	if err != nil {
		return fmt.Errorf("db: set deployment runtime: %w", err)
	}
	return requireAffected(res, "deployment", id)
}

// SetDeploymentPrevious links a deployment to the active deployment it replaced.
func (d *DB) SetDeploymentPrevious(ctx context.Context, id, previousID string) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE deployments SET previous_deployment_id = ?, updated_at = ? WHERE id = ?`,
		nullableString(previousID), Now(), id)
	if err != nil {
		return fmt.Errorf("db: set deployment previous: %w", err)
	}
	return requireAffected(res, "deployment", id)
}

// ActiveDeployment returns the newest ACTIVE deployment for a project.
func (d *DB) ActiveDeployment(ctx context.Context, projectID string) (*Deployment, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+deploymentColumns+` FROM deployments
		WHERE project_id = ? AND status = ? ORDER BY created_at DESC LIMIT 1`, projectID, DeployActive)
	return scanDeployment(row)
}

// ListDeployments returns recent deployments for a project, newest first.
func (d *DB) ListDeployments(ctx context.Context, projectID string, limit int) ([]Deployment, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := d.reader.QueryContext(ctx, `SELECT `+deploymentColumns+` FROM deployments
		WHERE project_id = ? ORDER BY created_at DESC LIMIT ?`, projectID, limit)
	if err != nil {
		return nil, fmt.Errorf("db: list deployments: %w", err)
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		dep, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *dep)
	}
	return out, rows.Err()
}

func scanDeployment(row interface{ Scan(...any) error }) (*Deployment, error) {
	var dep Deployment
	var created, updated string
	var oomKilled int
	err := row.Scan(&dep.ID, &dep.ProjectID, &dep.Status, &dep.CommitSHA, &dep.ImageRef,
		&dep.ImageID, &dep.ContainerID, &dep.HostPort, &dep.PreviousDeploymentID,
		&dep.Error, &dep.FailureReason, &dep.FailureExitCode, &oomKilled,
		&created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: deployment", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan deployment: %w", err)
	}
	dep.FailureOOMKilled = oomKilled != 0
	dep.CreatedAt = parseOrZero(created)
	dep.UpdatedAt = parseOrZero(updated)
	return &dep, nil
}

// PinnedImageIDs returns the active image plus images from the newest retain
// deployments. These must never be pruned.
func (d *DB) PinnedImageIDs(ctx context.Context, projectID string, retain int) ([]string, error) {
	if retain <= 0 {
		retain = 3
	}
	rows, err := d.reader.QueryContext(ctx, `
		SELECT DISTINCT image_id FROM (
			SELECT image_id FROM deployments
			WHERE project_id = ? AND image_id <> '' AND status = ?
			UNION ALL
			SELECT image_id FROM (
				SELECT image_id FROM deployments
				WHERE project_id = ? AND image_id <> ''
				ORDER BY created_at DESC LIMIT ?
			)
		) WHERE image_id <> ''
		ORDER BY image_id`, projectID, DeployActive, projectID, retain)
	if err != nil {
		return nil, fmt.Errorf("db: pinned image ids: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("db: scan pinned image: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RecordImage upserts a project image record used by garbage collection.
func (d *DB) RecordImage(ctx context.Context, projectID, imageRef, imageID string) error {
	if projectID == "" || imageRef == "" {
		return errors.New("db: project id and image ref are required")
	}
	now := Now()
	_, err := d.writer.ExecContext(ctx, `INSERT INTO images
		(id, project_id, image_ref, image_id, pinned, last_used_at, created_at)
		VALUES (?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(project_id, image_ref) DO UPDATE SET
		 image_id = excluded.image_id, last_used_at = excluded.last_used_at`,
		NewID("img"), projectID, imageRef, imageID, now, now)
	if err != nil {
		return fmt.Errorf("db: record image: %w", err)
	}
	return nil
}

// ListProjectImages returns tracked images newest first.
func (d *DB) ListProjectImages(ctx context.Context, projectID string) ([]Image, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT id, project_id, image_ref, image_id,
		pinned, last_used_at, created_at FROM images WHERE project_id = ? ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("db: list images: %w", err)
	}
	defer rows.Close()
	var out []Image
	for rows.Next() {
		var img Image
		var pinned int
		var lastUsed sql.NullString
		var created string
		if err := rows.Scan(&img.ID, &img.ProjectID, &img.ImageRef, &img.ImageID, &pinned, &lastUsed, &created); err != nil {
			return nil, fmt.Errorf("db: scan image: %w", err)
		}
		img.Pinned = pinned != 0
		if lastUsed.Valid {
			t := parseOrZero(lastUsed.String)
			img.LastUsedAt = &t
		}
		img.CreatedAt = parseOrZero(created)
		out = append(out, img)
	}
	return out, rows.Err()
}

// DeleteImageRecord removes a tracked image after Docker removed it.
func (d *DB) DeleteImageRecord(ctx context.Context, id string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM images WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete image record: %w", err)
	}
	return requireAffected(res, "image", id)
}

// UpsertRoute stores the hostname and Caddy id for a project without clearing
// its current deployment pointer.
func (d *DB) UpsertRoute(ctx context.Context, projectID, host, caddyID string) error {
	if projectID == "" || host == "" || caddyID == "" {
		return errors.New("db: route project id, host and caddy id are required")
	}
	now := Now()
	_, err := d.writer.ExecContext(ctx, `INSERT INTO project_routes
		(project_id, host, caddy_id, current_deployment_id, created_at, updated_at)
		VALUES (?, ?, ?, NULL, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET
		 host = excluded.host, caddy_id = excluded.caddy_id, updated_at = excluded.updated_at`,
		projectID, host, caddyID, now, now)
	if err != nil {
		return fmt.Errorf("db: upsert route: %w", err)
	}
	d.notify(ctx)
	return nil
}

// GetRoute returns a project's route metadata.
func (d *DB) GetRoute(ctx context.Context, projectID string) (*Route, error) {
	var r Route
	var created, updated string
	err := d.reader.QueryRowContext(ctx, `SELECT project_id, host, caddy_id,
		COALESCE(current_deployment_id, ''), created_at, updated_at
		FROM project_routes WHERE project_id = ?`, projectID).
		Scan(&r.ProjectID, &r.Host, &r.CaddyID, &r.CurrentDeploymentID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: route %s", ErrNotFound, projectID)
	}
	if err != nil {
		return nil, fmt.Errorf("db: get route: %w", err)
	}
	r.CreatedAt = parseOrZero(created)
	r.UpdatedAt = parseOrZero(updated)
	return &r, nil
}

// DeleteRoute removes route metadata.
func (d *DB) DeleteRoute(ctx context.Context, projectID string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM project_routes WHERE project_id = ?`, projectID)
	if err != nil {
		return fmt.Errorf("db: delete route: %w", err)
	}
	if err := requireAffected(res, "route", projectID); err != nil {
		return err
	}
	d.notify(ctx)
	return nil
}

// SetRouteDeployment points a route at the deployment now receiving traffic.
func (d *DB) SetRouteDeployment(ctx context.Context, projectID, deploymentID string) error {
	res, err := d.writer.ExecContext(ctx, `UPDATE project_routes SET current_deployment_id = ?, updated_at = ? WHERE project_id = ?`,
		nullableString(deploymentID), Now(), projectID)
	if err != nil {
		return fmt.Errorf("db: set route deployment: %w", err)
	}
	if err := requireAffected(res, "route", projectID); err != nil {
		return err
	}
	d.notify(ctx)
	return nil
}

// RestoreProject inserts or updates a project from a declarative snapshot.
// Existing slugs keep their current ID so local references stay valid.
func (d *DB) RestoreProject(ctx context.Context, p Project) (*Project, error) {
	if p.Name == "" || p.Slug == "" {
		return nil, errors.New("db: restore project requires name and slug")
	}
	if p.Branch == "" {
		p.Branch = "main"
	}
	if p.SourceType == "" {
		p.SourceType = SourceGit
	}
	if p.ID == "" {
		p.ID = NewID("prj")
	}
	if !safeID(p.ID) {
		return nil, fmt.Errorf("db: invalid project id %q", p.ID)
	}
	now := Now()

	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("db: begin restore project: %w", err)
	}
	defer tx.Rollback()

	var existingID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE slug = ? LIMIT 1`, p.Slug).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE id = ? LIMIT 1`, p.ID).Scan(&existingID)
	}
	switch {
	case err == nil:
		p.ID = existingID
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET name = ?, slug = ?, repo_url = ?,
			repo_full_name = ?, branch = ?, installation_id = ?, auto_deploy = ?,
			webhook_branch = ?, webhook_secret_enc = ?, source_type = ?, image_ref = ?,
			registry_id = ?, updated_at = ? WHERE id = ?`,
			p.Name, p.Slug, p.RepoURL, p.RepoFullName, p.Branch,
			nullableInt64(p.InstallationID), boolInt(p.AutoDeploy), p.WebhookBranch,
			nullableBytes(p.WebhookSecretEnc), p.SourceType, p.ImageRef,
			nullableString(p.RegistryID), now, p.ID); err != nil {
			return nil, fmt.Errorf("db: restore update project: %w", err)
		}
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects
			(id, name, slug, repo_url, repo_full_name, branch, repo_dir, owner_id, installation_id,
			 auto_deploy, webhook_branch, webhook_secret_enc, source_type, image_ref, registry_id,
			 created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, '', NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, p.Name, p.Slug, p.RepoURL, p.RepoFullName, p.Branch,
			nullableInt64(p.InstallationID), boolInt(p.AutoDeploy), p.WebhookBranch,
			nullableBytes(p.WebhookSecretEnc), p.SourceType, p.ImageRef,
			nullableString(p.RegistryID), now, now); err != nil {
			return nil, fmt.Errorf("db: restore insert project: %w", err)
		}
	default:
		return nil, fmt.Errorf("db: restore lookup project: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO project_build_configs (project_id, updated_at)
		VALUES (?, ?) ON CONFLICT(project_id) DO NOTHING`, p.ID, now); err != nil {
		return nil, fmt.Errorf("db: restore build config row: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("db: commit restore project: %w", err)
	}
	d.notify(ctx)
	return d.GetProject(ctx, p.ID)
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

// FindDeploymentByCommit returns the newest deployment for a commit.
func (d *DB) FindDeploymentByCommit(ctx context.Context, projectID, commit string) (*Deployment, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+deploymentColumns+` FROM deployments
		WHERE project_id = ? AND commit_sha = ? ORDER BY created_at DESC LIMIT 1`, projectID, commit)
	return scanDeployment(row)
}

// FindQueuedDeploymentByCommit returns a queued deployment waiting for a
// remote image.
func (d *DB) FindQueuedDeploymentByCommit(ctx context.Context, projectID, commit string) (*Deployment, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+deploymentColumns+` FROM deployments
		WHERE project_id = ? AND commit_sha = ? AND status = ? ORDER BY created_at DESC LIMIT 1`,
		projectID, commit, DeployQueued)
	return scanDeployment(row)
}
