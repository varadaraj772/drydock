package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// UpsertGitHubApp stores GitHub App metadata. PEM and webhook secret are
// encrypted blobs supplied by the secrets layer.
func (d *DB) UpsertGitHubApp(ctx context.Context, app GitHubApp) error {
	if app.ID == "" {
		app.ID = "default"
	}
	if app.AppID == 0 {
		return errors.New("db: github app id is required")
	}
	now := Now()
	_, err := d.writer.ExecContext(ctx, `INSERT INTO github_apps
		(id, app_id, slug, pem_enc, webhook_secret_enc, client_id, client_secret_enc, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		 app_id=excluded.app_id, slug=excluded.slug, pem_enc=excluded.pem_enc,
		 webhook_secret_enc=excluded.webhook_secret_enc, client_id=excluded.client_id,
		 client_secret_enc=excluded.client_secret_enc, updated_at=excluded.updated_at`,
		app.ID, app.AppID, app.Slug, app.PEMEnc, app.WebhookSecretEnc, app.ClientID,
		app.ClientSecretEnc, now, now)
	if err != nil {
		return fmt.Errorf("db: upsert github app: %w", err)
	}
	return nil
}

// GetGitHubApp returns the instance GitHub App record.
func (d *DB) GetGitHubApp(ctx context.Context) (*GitHubApp, error) {
	var a GitHubApp
	var created, updated string
	var clientSecret []byte
	err := d.reader.QueryRowContext(ctx, `SELECT id, app_id, slug, pem_enc, webhook_secret_enc,
		client_id, client_secret_enc, created_at, updated_at FROM github_apps WHERE id = 'default'`).
		Scan(&a.ID, &a.AppID, &a.Slug, &a.PEMEnc, &a.WebhookSecretEnc, &a.ClientID, &clientSecret, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: github app", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: get github app: %w", err)
	}
	a.ClientSecretEnc = clientSecret
	a.CreatedAt = parseOrZero(created)
	a.UpdatedAt = parseOrZero(updated)
	return &a, nil
}

// DeleteGitHubApp removes app metadata.
func (d *DB) DeleteGitHubApp(ctx context.Context) error {
	_, err := d.writer.ExecContext(ctx, `DELETE FROM github_apps WHERE id = 'default'`)
	return err
}

// UpsertGitHubInstallation records an installation.
func (d *DB) UpsertGitHubInstallation(ctx context.Context, inst GitHubInstallation) error {
	if inst.InstallationID == 0 {
		return errors.New("db: github installation id is required")
	}
	if inst.ID == "" {
		inst.ID = NewID("ghi")
	}
	now := Now()
	_, err := d.writer.ExecContext(ctx, `INSERT INTO github_installations
		(id, installation_id, account_login, account_type, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(installation_id) DO UPDATE SET
		 account_login=excluded.account_login, account_type=excluded.account_type,
		 updated_at=excluded.updated_at`,
		inst.ID, inst.InstallationID, inst.AccountLogin, inst.AccountType, now, now)
	if err != nil {
		return fmt.Errorf("db: upsert github installation: %w", err)
	}
	return nil
}

// ListGitHubInstallations returns known installations.
func (d *DB) ListGitHubInstallations(ctx context.Context) ([]GitHubInstallation, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT id, installation_id, account_login, account_type, created_at, updated_at
		FROM github_installations ORDER BY account_login`)
	if err != nil {
		return nil, fmt.Errorf("db: list github installations: %w", err)
	}
	defer rows.Close()
	var out []GitHubInstallation
	for rows.Next() {
		var i GitHubInstallation
		var created, updated string
		if err := rows.Scan(&i.ID, &i.InstallationID, &i.AccountLogin, &i.AccountType, &created, &updated); err != nil {
			return nil, fmt.Errorf("db: scan github installation: %w", err)
		}
		i.CreatedAt = parseOrZero(created)
		i.UpdatedAt = parseOrZero(updated)
		out = append(out, i)
	}
	return out, rows.Err()
}

// RecordWebhookDelivery returns true when the delivery has not been seen.
func (d *DB) RecordWebhookDelivery(ctx context.Context, deliveryID string) (bool, error) {
	if deliveryID == "" {
		return true, nil
	}
	res, err := d.writer.ExecContext(ctx, `INSERT INTO github_webhook_deliveries
		(delivery_id, processed_at) VALUES (?, ?) ON CONFLICT(delivery_id) DO NOTHING`,
		deliveryID, Now())
	if err != nil {
		return false, fmt.Errorf("db: record webhook delivery: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// FindProjectByRepoFullName returns the project bound to a GitHub repository.
func (d *DB) FindProjectByRepoFullName(ctx context.Context, fullName string) (*Project, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects
		WHERE lower(repo_full_name) = lower(?) LIMIT 1`, fullName)
	return scanProject(row)
}
