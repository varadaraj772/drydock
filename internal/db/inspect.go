package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Health is a read-only SQLite diagnostic snapshot.
type Health struct {
	JournalMode   string
	SchemaVersion int
	Integrity     string

	BackupConfigured   bool
	BackupEnabled      bool
	BackupS3Enabled    bool
	BackupLastRunAt    string
	BackupLastStatus   string
	BackupLastError    string
	BackupUploadStatus string
	BackupUploadError  string
	BackupRemoteKey    string
}

// Inspect opens a database read-only and reports WAL mode, schema version and
// integrity. It never migrates or writes to the file.
func Inspect(ctx context.Context, path string) (Health, error) {
	var health Health
	info, err := os.Stat(path)
	if err != nil {
		return health, err
	}
	if !info.Mode().IsRegular() {
		return health, fmt.Errorf("db: %s is not a regular file", path)
	}
	conn, err := sql.Open("sqlite", readerDSN(path, DefaultBusyTimeout))
	if err != nil {
		return health, fmt.Errorf("db: open inspect connection: %w", err)
	}
	defer conn.Close()
	if err := conn.PingContext(ctx); err != nil {
		return health, fmt.Errorf("db: inspect ping: %w", err)
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&health.JournalMode); err != nil {
		return health, fmt.Errorf("db: inspect journal_mode: %w", err)
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&health.SchemaVersion); err != nil {
		return health, fmt.Errorf("db: inspect user_version: %w", err)
	}
	rows, err := conn.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return health, fmt.Errorf("db: inspect integrity: %w", err)
	}
	defer rows.Close()
	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return health, fmt.Errorf("db: read integrity result: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return health, fmt.Errorf("db: inspect integrity: %w", err)
	}
	if len(results) == 0 {
		return health, errors.New("db: integrity check returned no result")
	}
	health.Integrity = strings.Join(results, "; ")
	var enabled, s3Enabled int
	err = conn.QueryRowContext(ctx, `SELECT enabled, s3_enabled, last_run_at, last_status, last_error
		FROM backup_config WHERE id = 1`).
		Scan(&enabled, &s3Enabled, &health.BackupLastRunAt, &health.BackupLastStatus, &health.BackupLastError)
	if err == nil {
		health.BackupConfigured = true
		health.BackupEnabled = enabled != 0
		health.BackupS3Enabled = s3Enabled != 0
	} else if !errors.Is(err, sql.ErrNoRows) {
		// Older schemas or a missing backup table are not inspection failures.
		health.BackupConfigured = false
	}
	if err := conn.QueryRowContext(ctx, `SELECT upload_status, upload_error, remote_key
		FROM backup_runs ORDER BY started_at DESC LIMIT 1`).
		Scan(&health.BackupUploadStatus, &health.BackupUploadError, &health.BackupRemoteKey); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		// Missing upload columns or tables do not break read-only inspection.
	}
	return health, nil
}
