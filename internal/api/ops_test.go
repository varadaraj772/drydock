package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func TestReloadEndpoint(t *testing.T) {
	env := newEnv(t, func(database *db.DB, manager *secrets.Manager, opts *api.Options) {
		opts.Pipeline = pipeline.New(pipeline.Options{
			DB: database, Secrets: manager,
			Deployer: activeDeployer{db: database},
			RootCtx:  context.Background(),
		})
	})
	project := env.createProject(t, "acme/reload", "main", db.BuildModeRemote, "reload.example.com")
	projectID := project["id"].(string)
	rec := env.request(t, http.MethodPost, "/api/projects/"+projectID+"/reload", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_local_image") {
		t.Fatalf("reload without image = %d %s", rec.Code, rec.Body.String())
	}
	active := &db.Deployment{
		ProjectID: projectID, Status: db.DeployActive, ImageRef: "local:1",
		ImageID: "sha256:local", ContainerID: "container-1", HostPort: 41000,
	}
	if err := env.db.CreateDeployment(context.Background(), active); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodPost, "/api/projects/"+projectID+"/reload", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("reload = %d %s", rec.Code, rec.Body.String())
	}
	var accepted struct {
		Deployment struct {
			ID      string `json:"id"`
			ImageID string `json:"image_id"`
		} `json:"deployment"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.Deployment.ID == "" || accepted.Deployment.ImageID != "sha256:local" {
		t.Fatalf("unexpected reload deployment: %+v", accepted.Deployment)
	}
}

func TestBackupEndpoints(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(dir, "backups")
	var manager *backup.Manager
	env := newEnv(t, func(database *db.DB, _ *secrets.Manager, opts *api.Options) {
		manager = backup.New(database, nil, config.Config{DataDir: dir, BackupDir: backupDir}, nil)
		opts.Backups = manager
	})
	rec := env.request(t, http.MethodGet, "/api/backups", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list backups = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPut, "/api/backups/config", map[string]any{
		"backup_enabled": true, "backup_interval": "@daily", "backup_dir": backupDir,
		"backup_retention_count": 3, "backup_include_services": false,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"@daily"`) {
		t.Fatalf("update config = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPut, "/api/backups/config", map[string]any{"backup_interval": "sometimes"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid interval = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/api/backups/run", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("run backup = %d %s", rec.Code, rec.Body.String())
	}
	var runResp struct {
		Result struct {
			SnapshotPath string `json:"snapshot_path"`
			Run          struct {
				Status string `json:"status"`
			} `json:"run"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &runResp); err != nil {
		t.Fatal(err)
	}
	if runResp.Result.Run.Status != "success" || runResp.Result.SnapshotPath == "" {
		t.Fatalf("unexpected backup result: %+v", runResp.Result)
	}
	if err := db.ValidateBackup(context.Background(), runResp.Result.SnapshotPath); err != nil {
		t.Fatalf("backup integrity: %v", err)
	}
	rec = env.request(t, http.MethodGet, "/api/backups", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "snapshots") {
		t.Fatalf("list backups after run = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMetricsEndpoint(t *testing.T) {
	env := newEnv(t, nil)
	project := env.createProject(t, "acme/metrics", "main", db.BuildModeRemote, "metrics.example.com")
	projectID := project["id"].(string)
	now := time.Now().UTC()
	if err := env.db.InsertMetricSample(context.Background(), &db.MetricSample{
		ProjectID: projectID, Timestamp: now.Add(-time.Minute),
		CPUPercent: 4, MemoryRSSMB: 20, MemoryLimitMB: 128, EventType: "sample",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.InsertMetricSample(context.Background(), &db.MetricSample{
		ProjectID: projectID, Timestamp: now.Add(-30 * time.Second), EventType: "oom_kill", Detail: "exit_code=137",
	}); err != nil {
		t.Fatal(err)
	}
	rec := env.request(t, http.MethodGet, "/api/projects/"+projectID+"/metrics?window=1h", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics = %d %s", rec.Code, rec.Body.String())
	}
	var report struct {
		Summary struct {
			SampleCount int `json:"sample_count"`
			CrashCount  int `json:"crash_count"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.SampleCount != 1 || report.Summary.CrashCount != 1 {
		t.Fatalf("unexpected metrics report: %+v", report)
	}
	rec = env.request(t, http.MethodGet, "/api/projects/"+projectID+"/metrics?window=bad", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad window = %d %s", rec.Code, rec.Body.String())
	}
}
