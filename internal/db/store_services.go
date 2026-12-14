package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const serviceColumns = `id, name, engine, image, username, password_enc, database_name,
	memory_limit_mb, cpu_cores, pids_limit, expose_port, volume_name, created_at, updated_at`

// CreateService stores a database add-on.
func (d *DB) CreateService(ctx context.Context, s *Service) error {
	if s == nil {
		return errors.New("db: service is nil")
	}
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || s.Engine == "" {
		return errors.New("db: service name and engine are required")
	}
	if len(s.PasswordEnc) == 0 {
		return errors.New("db: service password ciphertext is empty")
	}
	if s.ID == "" {
		s.ID = NewID("svc")
	}
	if s.VolumeName == "" {
		s.VolumeName = "drydock_svc_" + strings.TrimPrefix(s.ID, "svc_") + "_data"
	}
	now := Now()
	s.CreatedAt = parseOrZero(now)
	s.UpdatedAt = parseOrZero(now)
	_, err := d.writer.ExecContext(ctx, `INSERT INTO services
		(id, name, engine, image, username, password_enc, database_name,
		 memory_limit_mb, cpu_cores, pids_limit, expose_port, volume_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.Name, s.Engine, s.Image, s.Username, s.PasswordEnc, s.DatabaseName,
		s.MemoryLimitMB, s.CPUCores, s.PidsLimit, boolInt(s.ExposePort), s.VolumeName, now, now)
	if err != nil {
		return fmt.Errorf("db: create service: %w", err)
	}
	return nil
}

// GetService returns a service by ID.
func (d *DB) GetService(ctx context.Context, id string) (*Service, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+serviceColumns+` FROM services WHERE id = ?`, id)
	return scanService(row)
}

// GetServiceByName returns a service by its unique name.
func (d *DB) GetServiceByName(ctx context.Context, name string) (*Service, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+serviceColumns+` FROM services WHERE name = ?`, name)
	return scanService(row)
}

// ListServices returns all services ordered by name.
func (d *DB) ListServices(ctx context.Context) ([]Service, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+serviceColumns+` FROM services ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list services: %w", err)
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		s, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// UpdateService persists mutable service settings.
func (d *DB) UpdateService(ctx context.Context, s *Service) error {
	if s == nil || s.ID == "" {
		return errors.New("db: service id is required")
	}
	now := Now()
	res, err := d.writer.ExecContext(ctx, `UPDATE services SET
		image = ?, username = ?, password_enc = ?, database_name = ?,
		memory_limit_mb = ?, cpu_cores = ?, pids_limit = ?, expose_port = ?,
		updated_at = ? WHERE id = ?`,
		s.Image, s.Username, s.PasswordEnc, s.DatabaseName,
		s.MemoryLimitMB, s.CPUCores, s.PidsLimit, boolInt(s.ExposePort), now, s.ID)
	if err != nil {
		return fmt.Errorf("db: update service: %w", err)
	}
	if err := requireAffected(res, "service", s.ID); err != nil {
		return err
	}
	s.UpdatedAt = parseOrZero(now)
	return nil
}

// DeleteService removes the service row and all app links.
func (d *DB) DeleteService(ctx context.Context, id string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete service: %w", err)
	}
	return requireAffected(res, "service", id)
}

// LinkService links a service to an application.
func (d *DB) LinkService(ctx context.Context, projectID, serviceID string) error {
	if projectID == "" || serviceID == "" {
		return errors.New("db: project and service ids are required")
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO app_service_links
		(project_id, service_id, created_at) VALUES (?, ?, ?)
		ON CONFLICT(project_id, service_id) DO NOTHING`, projectID, serviceID, Now())
	if err != nil {
		return fmt.Errorf("db: link service: %w", err)
	}
	return nil
}

// UnlinkService removes an app/service link.
func (d *DB) UnlinkService(ctx context.Context, projectID, serviceID string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM app_service_links
		WHERE project_id = ? AND service_id = ?`, projectID, serviceID)
	if err != nil {
		return fmt.Errorf("db: unlink service: %w", err)
	}
	return requireAffected(res, "service link", serviceID)
}

// ListProjectServices returns services linked to one application.
func (d *DB) ListProjectServices(ctx context.Context, projectID string) ([]Service, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+prefixedServiceColumns("s")+` FROM services s
		JOIN app_service_links l ON l.service_id = s.id
		WHERE l.project_id = ? ORDER BY s.name`, projectID)
	if err != nil {
		return nil, fmt.Errorf("db: list project services: %w", err)
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		s, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// ListServiceProjects returns project IDs linked to a service.
func (d *DB) ListServiceProjects(ctx context.Context, serviceID string) ([]string, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT project_id FROM app_service_links
		WHERE service_id = ? ORDER BY project_id`, serviceID)
	if err != nil {
		return nil, fmt.Errorf("db: list service projects: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("db: scan service project: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// HasServiceLinks reports whether any project links a service.
func (d *DB) HasServiceLinks(ctx context.Context, projectID string) (bool, error) {
	var count int
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM app_service_links WHERE project_id = ?`, projectID).Scan(&count); err != nil {
		return false, fmt.Errorf("db: count service links: %w", err)
	}
	return count > 0, nil
}

func scanService(row interface{ Scan(...any) error }) (*Service, error) {
	var s Service
	var expose int
	var created, updated string
	err := row.Scan(&s.ID, &s.Name, &s.Engine, &s.Image, &s.Username, &s.PasswordEnc,
		&s.DatabaseName, &s.MemoryLimitMB, &s.CPUCores, &s.PidsLimit, &expose,
		&s.VolumeName, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: service", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan service: %w", err)
	}
	s.ExposePort = expose != 0
	s.CreatedAt = parseOrZero(created)
	s.UpdatedAt = parseOrZero(updated)
	return &s, nil
}

func prefixedServiceColumns(alias string) string {
	return fmt.Sprintf(`%[1]s.id, %[1]s.name, %[1]s.engine, %[1]s.image, %[1]s.username,
		%[1]s.password_enc, %[1]s.database_name, %[1]s.memory_limit_mb, %[1]s.cpu_cores,
		%[1]s.pids_limit, %[1]s.expose_port, %[1]s.volume_name, %[1]s.created_at, %[1]s.updated_at`, alias)
}

// ServiceLink is a project/service association for admin listings.
type ServiceLink struct {
	ProjectID string `json:"project_id"`
	ServiceID string `json:"service_id"`
	CreatedAt time.Time
}

// ListServiceLinks returns every app/service association.
func (d *DB) ListServiceLinks(ctx context.Context) ([]ServiceLink, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT project_id, service_id, created_at
		FROM app_service_links ORDER BY service_id, project_id`)
	if err != nil {
		return nil, fmt.Errorf("db: list service links: %w", err)
	}
	defer rows.Close()
	var out []ServiceLink
	for rows.Next() {
		var link ServiceLink
		var created string
		if err := rows.Scan(&link.ProjectID, &link.ServiceID, &created); err != nil {
			return nil, fmt.Errorf("db: scan service link: %w", err)
		}
		link.CreatedAt = parseOrZero(created)
		out = append(out, link)
	}
	return out, rows.Err()
}
