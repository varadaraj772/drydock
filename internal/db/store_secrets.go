package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PutSecretMaterial inserts or updates encrypted instance secret material.
// The name is a stable logical key such as "github_app_pem".
func (d *DB) PutSecretMaterial(ctx context.Context, name, kind string, ciphertext []byte) error {
	if name == "" {
		return errors.New("db: secret name is required")
	}
	if len(ciphertext) == 0 {
		return errors.New("db: secret ciphertext is empty")
	}
	now := Now()
	_, err := d.writer.ExecContext(ctx, `INSERT INTO secrets (name, kind, ciphertext, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
		 kind=excluded.kind, ciphertext=excluded.ciphertext, updated_at=excluded.updated_at`,
		name, kind, ciphertext, now, now)
	if err != nil {
		return fmt.Errorf("db: put secret material: %w", err)
	}
	return nil
}

// GetSecretMaterial returns one encrypted record.
func (d *DB) GetSecretMaterial(ctx context.Context, name string) (*SecretMaterial, error) {
	var s SecretMaterial
	var created, updated string
	err := d.reader.QueryRowContext(ctx, `SELECT name, kind, ciphertext, created_at, updated_at
		FROM secrets WHERE name = ?`, name).
		Scan(&s.Name, &s.Kind, &s.Ciphertext, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: secret %s", ErrNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("db: get secret material: %w", err)
	}
	s.CreatedAt = parseOrZero(created)
	s.UpdatedAt = parseOrZero(updated)
	return &s, nil
}

// ListSecretMaterials returns every encrypted record ordered by name.
func (d *DB) ListSecretMaterials(ctx context.Context) ([]SecretMaterial, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT name, kind, ciphertext, created_at, updated_at
		FROM secrets ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list secret materials: %w", err)
	}
	defer rows.Close()
	var out []SecretMaterial
	for rows.Next() {
		var s SecretMaterial
		var created, updated string
		if err := rows.Scan(&s.Name, &s.Kind, &s.Ciphertext, &created, &updated); err != nil {
			return nil, fmt.Errorf("db: scan secret material: %w", err)
		}
		s.CreatedAt = parseOrZero(created)
		s.UpdatedAt = parseOrZero(updated)
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteSecretMaterial removes a record.
func (d *DB) DeleteSecretMaterial(ctx context.Context, name string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM secrets WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("db: delete secret material: %w", err)
	}
	return requireAffected(res, "secret", name)
}

// PutSetting stores an opaque blob such as a hashed setup token.
func (d *DB) PutSetting(ctx context.Context, key string, value []byte) error {
	if key == "" {
		return errors.New("db: setting key is required")
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		key, value, Now())
	if err != nil {
		return fmt.Errorf("db: put setting: %w", err)
	}
	return nil
}

// GetSetting reads an opaque setting blob.
func (d *DB) GetSetting(ctx context.Context, key string) ([]byte, error) {
	var value []byte
	err := d.reader.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: setting %s", ErrNotFound, key)
	}
	if err != nil {
		return nil, fmt.Errorf("db: get setting: %w", err)
	}
	return value, nil
}

// DeleteSetting removes a setting.
func (d *DB) DeleteSetting(ctx context.Context, key string) error {
	res, err := d.writer.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
	if err != nil {
		return fmt.Errorf("db: delete setting: %w", err)
	}
	return requireAffected(res, "setting", key)
}
