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

	BackupConfigured bool
	BackupEnabled    bool
	BackupLastRunAt  string
	BackupLastStatus string
	BackupLastError  string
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
	var enabled int
	err = conn.QueryRowContext(ctx, `SELECT enabled, last_run_at, last_status, last_error
		FROM backup_config WHERE id = 1`).
		Scan(&enabled, &health.BackupLastRunAt, &health.BackupLastStatus, &health.BackupLastError)
	if err == nil {
		health.BackupConfigured = true
		health.BackupEnabled = enabled != 0
	} else if !errors.Is(err, sql.ErrNoRows) {
		// Older schemas or a missing backup table are not inspection failures.
		health.BackupConfigured = false
	}
	return health, nil
}
