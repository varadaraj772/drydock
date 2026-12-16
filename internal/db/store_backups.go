package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// GetBackupConfig returns the persisted backup configuration.
func (d *DB) GetBackupConfig(ctx context.Context) (*BackupConfig, error) {
	row := d.reader.QueryRowContext(ctx, `SELECT enabled, interval, backup_dir,
		retention_count, include_services, last_run_at, last_status, last_error, updated_at
		FROM backup_config WHERE id = 1`)
	var c BackupConfig
	var enabled, includeServices int
	var lastRunAt, updatedAt string
	err := row.Scan(&enabled, &c.Interval, &c.Dir, &c.RetentionCount, &includeServices,
		&lastRunAt, &c.LastStatus, &c.LastError, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: backup config", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("db: get backup config: %w", err)
	}
	c.Enabled = enabled != 0
	c.IncludeServices = includeServices != 0
	if lastRunAt != "" {
		c.LastRunAt = parseOrZero(lastRunAt)
	}
	c.UpdatedAt = parseOrZero(updatedAt)
	return &c, nil
}

// SaveBackupConfig upserts the backup configuration and status fields.
func (d *DB) SaveBackupConfig(ctx context.Context, c *BackupConfig) error {
	if c == nil {
		return errors.New("db: backup config is required")
	}
	if c.Interval == "" {
		c.Interval = "24h"
	}
	if c.RetentionCount <= 0 {
		c.RetentionCount = 7
	}
	now := Now()
	updated := now
	c.UpdatedAt = parseOrZero(updated)
	lastRun := ""
	if !c.LastRunAt.IsZero() {
		lastRun = c.LastRunAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := d.writer.ExecContext(ctx, `INSERT INTO backup_config
		(id, enabled, interval, backup_dir, retention_count, include_services,
		 last_run_at, last_status, last_error, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		 enabled=excluded.enabled, interval=excluded.interval, backup_dir=excluded.backup_dir,
		 retention_count=excluded.retention_count, include_services=excluded.include_services,
		 last_run_at=excluded.last_run_at, last_status=excluded.last_status,
		 last_error=excluded.last_error, updated_at=excluded.updated_at`,
		boolInt(c.Enabled), c.Interval, c.Dir, c.RetentionCount, boolInt(c.IncludeServices),
		lastRun, c.LastStatus, c.LastError, updated)
	if err != nil {
		return fmt.Errorf("db: save backup config: %w", err)
	}
	return nil
}

// UpdateBackupStatus records the outcome of a backup run without changing the
// schedule configuration.
func (d *DB) UpdateBackupStatus(ctx context.Context, finishedAt time.Time, status, errMsg string) error {
	if _, err := d.GetBackupConfig(ctx); errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: backup config", ErrNotFound)
	} else if err != nil {
		return err
	}
	when := finishedAt.UTC().Format(time.RFC3339Nano)
	res, err := d.writer.ExecContext(ctx, `UPDATE backup_config SET
		last_run_at = ?, last_status = ?, last_error = ?, updated_at = ? WHERE id = 1`,
		when, status, errMsg, Now())
	if err != nil {
		return fmt.Errorf("db: update backup status: %w", err)
	}
	return requireAffected(res, "backup config", "1")
}

// CreateBackupRun stores one backup run record.
func (d *DB) CreateBackupRun(ctx context.Context, run *BackupRun) error {
	if run == nil {
		return errors.New("db: backup run is required")
	}
	if run.ID == "" {
		run.ID = NewID("bkp")
	}
	now := Now()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = parseOrZero(now)
	}
	started := run.StartedAt.UTC().Format(time.RFC3339Nano)
	finished := run.FinishedAt.UTC().Format(time.RFC3339Nano)
	_, err := d.writer.ExecContext(ctx, `INSERT INTO backup_runs
		(id, started_at, finished_at, status, snapshot_path, snapshot_size,
		 service_files, pruned, error, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, started, finished, run.Status, run.SnapshotPath, run.SnapshotSize,
		run.ServiceFiles, run.Pruned, run.Error, now)
	if err != nil {
		return fmt.Errorf("db: create backup run: %w", err)
	}
	return nil
}

// ListBackupRuns returns recent backup runs ordered newest first.
func (d *DB) ListBackupRuns(ctx context.Context, limit int) ([]BackupRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.reader.QueryContext(ctx, `SELECT id, started_at, finished_at, status,
		snapshot_path, snapshot_size, service_files, pruned, error, created_at
		FROM backup_runs ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("db: list backup runs: %w", err)
	}
	defer rows.Close()
	var out []BackupRun
	for rows.Next() {
		var run BackupRun
		var started, finished, created string
		if err := rows.Scan(&run.ID, &started, &finished, &run.Status, &run.SnapshotPath,
			&run.SnapshotSize, &run.ServiceFiles, &run.Pruned, &run.Error, &created); err != nil {
			return nil, fmt.Errorf("db: scan backup run: %w", err)
		}
		run.StartedAt = parseOrZero(started)
		run.FinishedAt = parseOrZero(finished)
		run.CreatedAt = parseOrZero(created)
		out = append(out, run)
	}
	return out, rows.Err()
}
