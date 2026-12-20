package db

import (
	"context"
	"fmt"
)

// AddProjectMember grants a user access to a project.
func (d *DB) AddProjectMember(ctx context.Context, projectID, userID, role string) error {
	if role == "" {
		role = "member"
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO project_members
		(project_id, user_id, role, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(project_id, user_id) DO UPDATE SET role=excluded.role`,
		projectID, userID, role, Now())
	if err != nil {
		return fmt.Errorf("db: add project member: %w", err)
	}
	d.notify(ctx)
	return nil
}

// RemoveProjectMember revokes access.
func (d *DB) RemoveProjectMember(ctx context.Context, projectID, userID string) error {
	_, err := d.writer.ExecContext(ctx, `DELETE FROM project_members WHERE project_id = ? AND user_id = ?`,
		projectID, userID)
	if err != nil {
		return fmt.Errorf("db: remove project member: %w", err)
	}
	d.notify(ctx)
	return nil
}

// ListProjectMembers returns project access records.
func (d *DB) ListProjectMembers(ctx context.Context, projectID string) ([]ProjectMember, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT project_id, user_id, role, created_at
		FROM project_members WHERE project_id = ? ORDER BY created_at`, projectID)
	if err != nil {
		return nil, fmt.Errorf("db: list project members: %w", err)
	}
	defer rows.Close()
	var out []ProjectMember
	for rows.Next() {
		var m ProjectMember
		var created string
		if err := rows.Scan(&m.ProjectID, &m.UserID, &m.Role, &created); err != nil {
			return nil, fmt.Errorf("db: scan project member: %w", err)
		}
		m.CreatedAt = parseOrZero(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// UserCanAccessProject reports admin access or explicit membership.
func (d *DB) UserCanAccessProject(ctx context.Context, userID, projectID string) (bool, error) {
	var allowed int
	err := d.reader.QueryRowContext(ctx, `SELECT CASE
		WHEN EXISTS (SELECT 1 FROM users WHERE id = ? AND role = 'admin') THEN 1
		WHEN EXISTS (SELECT 1 FROM project_members WHERE user_id = ? AND project_id = ?) THEN 1
		ELSE 0 END`, userID, userID, projectID).Scan(&allowed)
	if err != nil {
		return false, fmt.Errorf("db: check project access: %w", err)
	}
	return allowed == 1, nil
}

// ListProjectsForUser returns all projects for admins and member projects for
// everyone else.
func (d *DB) ListProjectsForUser(ctx context.Context, userID string) ([]Project, error) {
	user, err := d.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + projectColumns + ` FROM projects ORDER BY created_at DESC`
	args := []any{}
	if user.Role != "admin" {
		query = `SELECT ` + prefixedProjectColumns("p") + ` FROM projects p
			JOIN project_members pm ON pm.project_id = p.id
			WHERE pm.user_id = ? ORDER BY p.created_at DESC`
		args = append(args, userID)
	}
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list projects for user: %w", err)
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

func prefixedProjectColumns(alias string) string {
	return fmt.Sprintf(`%[1]s.id, %[1]s.name, %[1]s.slug, %[1]s.repo_url, %[1]s.repo_full_name,
		%[1]s.branch, %[1]s.repo_dir, COALESCE(%[1]s.owner_id, ''), COALESCE(%[1]s.installation_id, 0),
		%[1]s.auto_deploy, COALESCE(%[1]s.webhook_branch, ''), %[1]s.webhook_secret_enc,
		%[1]s.source_type, %[1]s.image_ref, COALESCE(%[1]s.registry_id, ''),
		%[1]s.previous_healthy_image_ref, %[1]s.previous_healthy_image_id,
		%[1]s.previous_healthy_commit_sha, %[1]s.previous_healthy_config,
		COALESCE(NULLIF(%[1]s.server_id, ''), 'local'), %[1]s.template_initial_pending,
		%[1]s.created_at, %[1]s.updated_at`, alias)
}
