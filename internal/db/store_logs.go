package db

import (
	"context"
	"fmt"
)

// AppendLog persists one already redacted log line and returns it with the
// assigned sequence number.
func (d *DB) AppendLog(ctx context.Context, deploymentID, stream, line string) (*LogEntry, error) {
	if deploymentID == "" {
		return nil, fmt.Errorf("db: deployment id is required for log")
	}
	if stream == "" {
		stream = "stdout"
	}
	now := Now()
	var entry LogEntry
	entry.DeploymentID = deploymentID
	entry.Stream = stream
	entry.Line = line
	entry.CreatedAt = parseOrZero(now)
	err := d.writer.QueryRowContext(ctx, `INSERT INTO deployment_logs
		(deployment_id, seq, stream, line, created_at)
		VALUES (?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM deployment_logs WHERE deployment_id = ?), ?, ?, ?)
		RETURNING id, seq`,
		deploymentID, deploymentID, stream, line, now).Scan(&entry.ID, &entry.Seq)
	if err != nil {
		return nil, fmt.Errorf("db: append log: %w", err)
	}
	return &entry, nil
}

// ListLogs returns persisted log lines after a sequence number.
func (d *DB) ListLogs(ctx context.Context, deploymentID string, afterSeq int64, limit int) ([]LogEntry, error) {
	if limit <= 0 || limit > 2000 {
		limit = 2000
	}
	rows, err := d.reader.QueryContext(ctx, `SELECT id, deployment_id, seq, stream, line, created_at
		FROM deployment_logs WHERE deployment_id = ? AND seq > ?
		ORDER BY seq LIMIT ?`, deploymentID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("db: list logs: %w", err)
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		var created string
		if err := rows.Scan(&e.ID, &e.DeploymentID, &e.Seq, &e.Stream, &e.Line, &created); err != nil {
			return nil, fmt.Errorf("db: scan log: %w", err)
		}
		e.CreatedAt = parseOrZero(created)
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountLogs returns the persisted log line count for a deployment.
func (d *DB) CountLogs(ctx context.Context, deploymentID string) (int64, error) {
	var n int64
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM deployment_logs WHERE deployment_id = ?`, deploymentID).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count logs: %w", err)
	}
	return n, nil
}
