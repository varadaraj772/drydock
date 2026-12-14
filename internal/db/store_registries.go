package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const registryColumns = `id, name, host, username, password_enc, created_at, updated_at`

// CreateRegistry inserts an encrypted registry credential.
func (d *DB) CreateRegistry(ctx context.Context, r *Registry) error {
	if r == nil {
		return errors.New("db: registry is nil")
	}
	r.Name = strings.TrimSpace(r.Name)
	r.Host = strings.TrimSpace(r.Host)
	if r.Name == "" || r.Host == "" {
		return errors.New("db: registry name and host are required")
	}
	if len(r.PasswordEnc) == 0 {
		return errors.New("db: registry password ciphertext is empty")
	}
	if r.ID == "" {
		r.ID = NewID("reg")
	}
	now := Now()
	r.CreatedAt = parseOrZero(now)
	r.UpdatedAt = parseOrZero(now)
	_, err := d.writer.ExecContext(ctx, `INSERT INTO registries
		(id, name, host, username, password_enc, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Name, r.Host, r.Username, r.PasswordEnc, now, now)
	if err != nil {
		return fmt.Errorf("db: create registry: %w", err)
	}
	return nil
}

// GetRegistry returns a registry by ID.
func (d *DB) GetRegistry(ctx context.Context, id string) (*Registry, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+registryColumns+` FROM registries WHERE id = ?`, id)
	return scanRegistry(row)
}

// ListRegistries returns registries ordered by name.
func (d *DB) ListRegistries(ctx context.Context) ([]Registry, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+registryColumns+` FROM registries ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list registries: %w", err)
	}
	defer rows.Close()
	var out []Registry
	for rows.Next() {
		r, err := scanRegistry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// UpdateRegistry persists mutable registry fields. An empty password keeps the
// existing ciphertext.
func (d *DB) UpdateRegistry(ctx context.Context, r *Registry) error {
	if r == nil || r.ID == "" {
		return errors.New("db: registry id is required")
	}
	now := Now()
	res, err := d.writer.ExecContext(ctx, `UPDATE registries SET
		name = ?, host = ?, username = ?, password_enc = ?, updated_at = ? WHERE id = ?`,
		r.Name, r.Host, r.Username, r.PasswordEnc, now, r.ID)
	if err != nil {
		return fmt.Errorf("db: update registry: %w", err)
	}
	if err := requireAffected(res, "registry", r.ID); err != nil {
		return err
	}
	r.UpdatedAt = parseOrZero(now)
	return nil
}

// DeleteRegistry removes a credential and clears it from projects.
func (d *DB) DeleteRegistry(ctx context.Context, id string) error {
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: begin delete registry: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE projects SET registry_id = NULL, updated_at = ? WHERE registry_id = ?`, Now(), id); err != nil {
		return fmt.Errorf("db: clear project registry: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM registries WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: delete registry: %w", err)
	}
	if err := requireAffected(res, "registry", id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit delete registry: %w", err)
	}
	d.notify(ctx)
	return nil
}

func scanRegistry(row interface{ Scan(...any) error }) (*Registry, error) {
	var r Registry
	var created, updated string
	err := row.Scan(&r.ID, &r.Name, &r.Host, &r.Username, &r.PasswordEnc, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: registry", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: scan registry: %w", err)
	}
	r.CreatedAt = parseOrZero(created)
	r.UpdatedAt = parseOrZero(updated)
	return &r, nil
}
