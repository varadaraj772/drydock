package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Backup creates an online-consistent SQLite snapshot with VACUUM INTO. The
// source database may be serving traffic in WAL mode. The destination must not
// already exist.
func Backup(ctx context.Context, dbPath, outPath string) (int64, error) {
	if strings.TrimSpace(dbPath) == "" || strings.TrimSpace(outPath) == "" {
		return 0, errors.New("db: backup source and destination are required")
	}
	if info, err := os.Stat(dbPath); err != nil {
		return 0, fmt.Errorf("db: backup source: %w", err)
	} else if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("db: backup source %s is not a regular file", dbPath)
	}
	if _, err := os.Stat(outPath); err == nil {
		return 0, fmt.Errorf("db: backup destination %s already exists", outPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("db: backup destination: %w", err)
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("db: create backup directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".drydock-backup-*")
	if err != nil {
		return 0, fmt.Errorf("db: create backup temp: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return 0, err
	}
	// VACUUM INTO requires that the destination does not already exist.
	if err := os.Remove(tmpName); err != nil {
		return 0, err
	}
	defer os.Remove(tmpName)

	conn, err := sql.Open("sqlite", writerDSN(dbPath, DefaultBusyTimeout))
	if err != nil {
		return 0, fmt.Errorf("db: open backup source: %w", err)
	}
	defer conn.Close()
	if err := conn.PingContext(ctx); err != nil {
		return 0, fmt.Errorf("db: ping backup source: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, tmpName); err != nil {
		return 0, fmt.Errorf("db: vacuum into backup: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return 0, fmt.Errorf("db: chmod backup: %w", err)
	}
	if err := syncPath(tmpName); err != nil {
		return 0, fmt.Errorf("db: sync backup: %w", err)
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return 0, fmt.Errorf("db: publish backup: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return 0, fmt.Errorf("db: sync backup directory: %w", err)
	}
	info, err := os.Stat(outPath)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// ValidateBackup runs SQLite's full integrity check against a snapshot.
func ValidateBackup(ctx context.Context, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("db: snapshot: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("db: snapshot %s is not a regular file", path)
	}
	conn, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return fmt.Errorf("db: open snapshot: %w", err)
	}
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("db: integrity check: %w", err)
	}
	defer rows.Close()
	checked := false
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return fmt.Errorf("db: read integrity result: %w", err)
		}
		checked = true
		if !strings.EqualFold(result, "ok") {
			return fmt.Errorf("db: snapshot integrity check failed: %s", result)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("db: integrity check: %w", err)
	}
	if !checked {
		return errors.New("db: snapshot integrity check returned no result")
	}
	return nil
}

// Restore validates a snapshot and atomically replaces the target database.
// The daemon must be stopped before calling Restore.
func Restore(ctx context.Context, snapshotPath, dbPath string) error {
	if strings.TrimSpace(snapshotPath) == "" || strings.TrimSpace(dbPath) == "" {
		return errors.New("db: snapshot and target database paths are required")
	}
	if err := ValidateBackup(ctx, snapshotPath); err != nil {
		return err
	}
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("db: create restore directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".drydock-restore-*")
	if err != nil {
		return fmt.Errorf("db: create restore temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	src, err := os.Open(snapshotPath)
	if err != nil {
		tmp.Close()
		return fmt.Errorf("db: open snapshot: %w", err)
	}
	_, copyErr := io.Copy(tmp, src)
	closeSrcErr := src.Close()
	if copyErr != nil {
		tmp.Close()
		return fmt.Errorf("db: copy snapshot: %w", copyErr)
	}
	if closeSrcErr != nil {
		tmp.Close()
		return fmt.Errorf("db: close snapshot: %w", closeSrcErr)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("db: sync restore temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("db: close restore temp: %w", err)
	}
	if err := os.Rename(tmpName, dbPath); err != nil {
		return fmt.Errorf("db: replace database: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(dbPath + suffix)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("db: sync restore directory: %w", err)
	}
	return nil
}

func readOnlyDSN(path string) string {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("_busy_timeout", fmt.Sprintf("%d", DefaultBusyTimeout.Milliseconds()))
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	return u.String()
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
