package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
)

func TestBackupConfigAndRuns(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.GetBackupConfig(ctx); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("missing config error = %v", err)
	}
	cfg := &db.BackupConfig{
		Enabled: true, Interval: "@daily", Dir: t.TempDir(),
		RetentionCount: 5, IncludeServices: false,
	}
	if err := d.SaveBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.Interval != "@daily" || got.RetentionCount != 5 || got.IncludeServices {
		t.Fatalf("unexpected config: %+v", got)
	}
	finished := time.Now().UTC().Add(time.Minute)
	if err := d.UpdateBackupStatus(ctx, finished, "success", ""); err != nil {
		t.Fatal(err)
	}
	got, err = d.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastStatus != "success" || got.LastRunAt.IsZero() || got.Interval != "@daily" {
		t.Fatalf("status update lost config: %+v", got)
	}

	base := time.Now().UTC()
	older := &db.BackupRun{
		ID: "bkp_old", StartedAt: base.Add(-time.Hour), FinishedAt: base.Add(-time.Hour + time.Second),
		Status: "success", SnapshotPath: "/tmp/old.db", SnapshotSize: 10,
	}
	newer := &db.BackupRun{
		ID: "bkp_new", StartedAt: base, FinishedAt: base.Add(time.Second),
		Status: "failed", Error: "dump failed", ServiceFiles: 1, Pruned: 2,
	}
	if err := d.CreateBackupRun(ctx, older); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateBackupRun(ctx, newer); err != nil {
		t.Fatal(err)
	}
	runs, err := d.ListBackupRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != "bkp_new" || runs[1].ID != "bkp_old" {
		t.Fatalf("runs order = %+v", runs)
	}
	if runs[0].ServiceFiles != 1 || runs[0].Pruned != 2 || runs[0].Error != "dump failed" {
		t.Fatalf("run fields lost: %+v", runs[0])
	}
}

func TestProjectMetricsPersistenceAndPrune(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Metrics", "metrics", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	oldTime := now.Add(-25 * time.Hour)
	samples := []*db.MetricSample{
		{ProjectID: project.ID, Timestamp: oldTime, CPUPercent: 1, MemoryRSSMB: 10, MemoryLimitMB: 64, EventType: "sample"},
		{ProjectID: project.ID, Timestamp: now.Add(-10 * time.Minute), CPUPercent: 5, MemoryRSSMB: 20, MemoryLimitMB: 64, EventType: "sample"},
		{ProjectID: project.ID, Timestamp: now.Add(-5 * time.Minute), CPUPercent: 0, EventType: "rollback", Detail: "stability"},
	}
	for _, sample := range samples {
		if err := d.InsertMetricSample(ctx, sample); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.ListProjectMetrics(ctx, project.ID, now.Add(-time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("recent rows = %d, want 2", len(rows))
	}
	if rows[0].EventType != "sample" || rows[1].EventType != "rollback" {
		t.Fatalf("unexpected order: %+v", rows)
	}
	if rows[0].Timestamp.After(rows[1].Timestamp) {
		t.Fatalf("rows are not chronological: %+v", rows)
	}
	if err := d.InsertMetricEvent(ctx, project.ID, "reload", "config"); err != nil {
		t.Fatal(err)
	}
	pruned, err := d.PruneProjectMetrics(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
	all, err := d.ListProjectMetrics(ctx, project.ID, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("remaining rows = %d, want 3", len(all))
	}
}
