package db

import (
	"context"
	"fmt"
	"time"
)

const metricTimeLayout = "2006-01-02T15:04:05.000000000Z"

// InsertMetricSample stores one bounded project metric point.
func (d *DB) InsertMetricSample(ctx context.Context, sample *MetricSample) error {
	if sample == nil || sample.ProjectID == "" {
		return fmt.Errorf("db: metric project id is required")
	}
	if sample.Timestamp.IsZero() {
		sample.Timestamp = time.Now().UTC()
	}
	if sample.EventType == "" {
		sample.EventType = "sample"
	}
	// Fixed-width UTC timestamps keep lexical range and ordering queries
	// deterministic while remaining human-readable.
	ts := sample.Timestamp.UTC().Format(metricTimeLayout)
	_, err := d.writer.ExecContext(ctx, `INSERT INTO project_metrics
		(project_id, timestamp, cpu_percent, memory_rss_mb, memory_limit_mb, event_type, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		sample.ProjectID, ts, sample.CPUPercent, sample.MemoryRSSMB, sample.MemoryLimitMB,
		sample.EventType, sample.Detail)
	if err != nil {
		return fmt.Errorf("db: insert metric sample: %w", err)
	}
	return nil
}

// InsertMetricEvent records a lifecycle marker in the project timeline.
func (d *DB) InsertMetricEvent(ctx context.Context, projectID, eventType, detail string) error {
	return d.InsertMetricSample(ctx, &MetricSample{
		ProjectID: projectID,
		Timestamp: time.Now().UTC(),
		EventType: eventType,
		Detail:    detail,
	})
}

// ListProjectMetrics returns up to limit rows since from in chronological
// order. The caller-supplied limit is capped.
func (d *DB) ListProjectMetrics(ctx context.Context, projectID string, from time.Time, limit int) ([]MetricSample, error) {
	if projectID == "" {
		return nil, fmt.Errorf("db: metric project id is required")
	}
	if limit <= 0 || limit > 5000 {
		limit = 2000
	}
	if from.IsZero() {
		from = time.Unix(0, 0).UTC()
	}
	since := from.UTC().Format(metricTimeLayout)
	rows, err := d.reader.QueryContext(ctx, `SELECT id, project_id, timestamp, cpu_percent,
		memory_rss_mb, memory_limit_mb, event_type, detail
		FROM project_metrics WHERE project_id = ? AND timestamp >= ?
		ORDER BY timestamp DESC, id DESC LIMIT ?`, projectID, since, limit)
	if err != nil {
		return nil, fmt.Errorf("db: list project metrics: %w", err)
	}
	defer rows.Close()
	var out []MetricSample
	for rows.Next() {
		var sample MetricSample
		var ts string
		if err := rows.Scan(&sample.ID, &sample.ProjectID, &ts, &sample.CPUPercent,
			&sample.MemoryRSSMB, &sample.MemoryLimitMB, &sample.EventType, &sample.Detail); err != nil {
			return nil, fmt.Errorf("db: scan metric sample: %w", err)
		}
		sample.Timestamp = parseOrZero(ts)
		out = append(out, sample)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: list project metrics: %w", err)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// PruneProjectMetrics deletes rows older than before.
func (d *DB) PruneProjectMetrics(ctx context.Context, before time.Time) (int64, error) {
	cutoff := before.UTC().Format(metricTimeLayout)
	res, err := d.writer.ExecContext(ctx, `DELETE FROM project_metrics WHERE timestamp < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("db: prune project metrics: %w", err)
	}
	return res.RowsAffected()
}
