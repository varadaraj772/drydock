package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
)

type fakeServices struct {
	services []db.Service
	calls    []string
	fail     string
}

func (f *fakeServices) List(context.Context) ([]db.Service, error) { return f.services, nil }

func (f *fakeServices) Status(context.Context, *db.Service) addons.Status {
	return addons.Status{State: "running"}
}

func (f *fakeServices) Backup(_ context.Context, service *db.Service, outPath string) (int64, error) {
	if service.Name == f.fail {
		return 0, errors.New("dump failed")
	}
	if err := os.WriteFile(outPath, []byte("native-dump-"+service.Name), 0o600); err != nil {
		return 0, err
	}
	f.calls = append(f.calls, outPath)
	return 16, nil
}

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestParseInterval(t *testing.T) {
	cases := map[string]time.Duration{
		"@hourly": time.Hour,
		"@daily":  24 * time.Hour,
		"@weekly": 7 * 24 * time.Hour,
		"6h":      6 * time.Hour,
		"24h":     24 * time.Hour,
	}
	for raw, want := range cases {
		got, err := ParseInterval(raw)
		if err != nil || got != want {
			t.Fatalf("ParseInterval(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "0s", "-1h", "sometimes"} {
		if _, err := ParseInterval(raw); err == nil {
			t.Fatalf("ParseInterval(%q) accepted invalid value", raw)
		}
	}
}

func TestRunScheduledSnapshotServicesAndRetention(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.CreateProject(ctx, "App", "app", "", "main", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	backupDir := filepath.Join(dir, "backups")
	cfg := config.Config{
		DataDir: dir, BackupDir: backupDir, BackupInterval: "24h",
		BackupRetention: 2, BackupIncludeServices: true,
	}
	services := &fakeServices{services: []db.Service{{ID: "svc_1", Name: "primary", Engine: db.ServicePostgres}}}
	manager := New(d, services, cfg, nil)
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	manager.Now = func() time.Time { return now }
	if _, err := manager.EnsureConfig(ctx); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "notes.txt"), []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		now = now.Add(time.Hour)
		result, err := manager.RunScheduled(ctx)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if result.Run.Status != "success" || result.SnapshotPath == "" || result.SnapshotSize <= 0 {
			t.Fatalf("run %d result = %+v", i, result)
		}
		if result.ServiceFiles != 1 {
			t.Fatalf("run %d service files = %d, want 1", i, result.ServiceFiles)
		}
		if err := db.ValidateBackup(ctx, result.SnapshotPath); err != nil {
			t.Fatalf("run %d snapshot integrity: %v", i, err)
		}
	}
	snapshots, err := manager.ListSnapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 4 {
		t.Fatalf("snapshots = %d, want 4 (2 newest sets x sqlite + service)", len(snapshots))
	}
	if _, err := os.Stat(filepath.Join(backupDir, "notes.txt")); err != nil {
		t.Fatalf("unrelated file removed: %v", err)
	}
	runs, err := d.ListBackupRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || runs[0].Status != "success" || runs[0].Pruned == 0 {
		t.Fatalf("unexpected runs: %+v", runs)
	}
	gotCfg, err := manager.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotCfg.LastStatus != "success" || gotCfg.LastRunAt.IsZero() {
		t.Fatalf("last status not recorded: %+v", gotCfg)
	}
}

func TestRunScheduledRecordsServiceFailure(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Config{DataDir: dir, BackupDir: filepath.Join(dir, "backups"), BackupIncludeServices: true}
	services := &fakeServices{
		services: []db.Service{{ID: "svc_1", Name: "broken", Engine: db.ServicePostgres}},
		fail:     "broken",
	}
	manager := New(d, services, cfg, nil)
	manager.Now = func() time.Time { return time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC) }
	result, err := manager.RunScheduled(ctx)
	if err == nil || !strings.Contains(err.Error(), "dump failed") {
		t.Fatalf("error = %v, want service failure", err)
	}
	if result.Run.Status != "failed" || result.SnapshotPath == "" {
		t.Fatalf("result = %+v", result)
	}
	gotCfg, err := manager.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotCfg.LastStatus != "failed" || !strings.Contains(gotCfg.LastError, "dump failed") {
		t.Fatalf("last status = %+v", gotCfg)
	}
}

func TestPruneEdgeCases(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	dir := t.TempDir()
	backupDir := filepath.Join(dir, "backups")
	manager := New(d, nil, config.Config{DataDir: dir, BackupDir: backupDir}, nil)
	manager.Now = func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }
	if _, err := manager.EnsureConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Prune(ctx, 1); err != nil {
		t.Fatalf("prune missing directory: %v", err)
	}
	if _, err := manager.Prune(ctx, 0); err == nil {
		t.Fatal("prune keep=0 was accepted")
	}
	// Add matching sets and check keep > sets is a no-op.
	for i := 0; i < 2; i++ {
		manager.Now = func() time.Time { return time.Date(2026, 12, 16, 10+i, 0, 0, 0, time.UTC) }
		if _, err := manager.RunScheduled(ctx); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := manager.Prune(ctx, 10)
	if err != nil || removed != 0 {
		t.Fatalf("prune keep=10 removed=%d err=%v", removed, err)
	}
	if _, _, _, ok := parseBackupFilename("not-a-backup.db"); ok {
		t.Fatal("unrelated filename parsed as backup")
	}
	if _, _, _, ok := parseBackupFilename("drydock-bad.db"); ok {
		t.Fatal("bad timestamp parsed as backup")
	}
}

func TestSchedulerRunsWhenDueAndStops(t *testing.T) {
	d := openTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	cfg := config.Config{
		DataDir: dir, BackupDir: filepath.Join(dir, "backups"),
		BackupEnabled: true, BackupInterval: "1h", BackupRetention: 2,
	}
	manager := New(d, nil, cfg, nil)
	manager.Now = func() time.Time { return time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC) }
	manager.Tick = 10 * time.Millisecond
	manager.Start(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := d.GetBackupConfig(ctx)
		if err == nil && !got.LastRunAt.IsZero() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	manager.Wait()
	got, err := d.GetBackupConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.LastStatus != "success" {
		t.Fatalf("scheduler last status = %q, error = %q", got.LastStatus, got.LastError)
	}
}
